# GophProfile

Сервис аватарок: принимает изображения, хранит оригиналы и миниатюры в S3,
метаданные — в PostgreSQL, а тяжёлую работу (миниатюры, удаление файлов)
выполняет асинхронно воркер через RabbitMQ. Техническое задание —
[SPECIFICATION.md](SPECIFICATION.md).

## Быстрый старт

Нужен только Docker:

```sh
docker compose -f deploy/docker/docker-compose.yml up -d --build   # или: make up
```

| Адрес | Что там |
|---|---|
| http://localhost:8080/web/upload | форма загрузки |
| http://localhost:8080/web/gallery/{user_id} | галерея пользователя |
| http://localhost:8080/health | состояние компонентов |
| http://localhost:15672 | RabbitMQ (gophprofile / gophprofile) |
| http://localhost:9001 | консоль MinIO (gophprofile / gophprofile) |

Остановка: `make down`; с удалением данных — `docker compose -f deploy/docker/docker-compose.yml down -v`.

## Деплой в Kubernetes

Все компоненты — приложение, PostgreSQL, RabbitMQ, MinIO и стек наблюдаемости —
упакованы в umbrella-чарт `deploy/helm/gophprofile`: свои шаблоны для приложения,
зависимости bitnami и kube-prometheus-stack зафиксированы в `charts/`.
Нужны кластер (minikube, Rancher Desktop, kind) и Helm 3.

```sh
# 1. Образ приложения — в container runtime кластера:
nerdctl --namespace k8s.io build -t gophprofile:latest -f deploy/docker/Dockerfile .   # Rancher Desktop
# minikube: docker build -t gophprofile:latest -f deploy/docker/Dockerfile . && minikube image load gophprofile:latest

# 2. Установка. Локальный стенд (NodePort, по одной реплике):
helm install gophprofile deploy/helm/gophprofile -f deploy/helm/gophprofile/values-dev.yaml
# Дефолтная конфигурация (Ingress gophprofile.local, класс nginx):
helm install gophprofile deploy/helm/gophprofile
```

После установки Helm печатает памятку с адресами и командами `kubectl port-forward`
для приложения, Grafana, Prometheus, Alertmanager, Jaeger, MinIO и RabbitMQ;
повторить её: `helm get notes gophprofile`.

| Values | Окружение |
|---|---|
| `values.yaml` | дефолт: Ingress nginx, HPA выключен, реплики server=2/worker=1 |
| `values-dev.yaml` | локальный стенд: NodePort без Ingress, по одной реплике, диски 2Gi |
| `values-prod.yaml` | внешние БД и брокер, HPA включён, TLS Ingress; секреты — через заранее созданный Secret |

- Миграции БД применяет Job `<release>-gophprofile-migrations` (hook
  post-install/pre-upgrade, ждёт готовности PostgreSQL).
- HPA по CPU/RAM: `--set server.autoscaling.enabled=true --set worker.autoscaling.enabled=true`
  (пороги и границы реплик — в `server.autoscaling`/`worker.autoscaling`).
- Для Ingress нужен контроллер: `minikube addons enable ingress`; хост
  `gophprofile.local` добавьте в `/etc/hosts`. Лимит тела запроса — аннотация
  `nginx.ingress.kubernetes.io/proxy-body-size: 11m`: она относится ко всему
  телу, а файл в 10 МиБ несёт ещё границы multipart, поэтому лимит с запасом.
  Размер самого файла (10 МиБ) проверяет приложение и отвечает `413` с `max_size`.
- За Ingress IP клиента берётся из `X-Forwarded-For`, но только если запрос
  пришёл из подсетей `TRUSTED_PROXIES` — укажите pod CIDR кластера
  (`kubectl get nodes -o jsonpath='{.items[*].spec.podCIDR}'`), иначе лимит
  частоты запросов будет считать всех клиентов одним — адресом контроллера.
- Поды приложения работают под non-root (uid 10001), сетевой трафик ограничен
  NetworkPolicy; ServiceAccount не имеет прав Kubernetes API.
- Удаление: `helm uninstall gophprofile`; PVC зависимостей остаются — при
  необходимости удалите их вручную.

**Секреты в продакшен.** Значения `secrets` в values (и тем более `--set`)
попадают в сохранённые значения релиза и историю команд. Для продакшена Secret
создаётся в кластере заранее — контроллером (external-secrets, sealed-secrets,
SOPS) или вручную — а чарт только ссылается на него через `existingSecret`:

```sh
kubectl create secret generic gophprofile-secrets \
  --from-literal=DATABASE_DSN='postgres://user:pass@managed-db:5432/gophprofile?sslmode=require' \
  --from-literal=RABBITMQ_URL='amqps://user:pass@managed-broker:5671/' \
  --from-literal=S3_ACCESS_KEY='…' --from-literal=S3_SECRET_KEY='…'

helm install gophprofile deploy/helm/gophprofile -f deploy/helm/gophprofile/values-prod.yaml
```

В `values-prod.yaml` задано `existingSecret: gophprofile-secrets`: чарт свой
Secret не создаёт, ключи должны называться как в команде выше.

## Архитектура

```
 браузер / клиент
        │ HTTP
        ▼
 ┌─────────────┐  метаданные  ┌────────────┐
 │   server    │─────────────▶│ PostgreSQL │◀──────┐
 │ (cmd/server)│              └────────────┘       │
 │             │  оригиналы   ┌────────────┐       │
 │             │─────────────▶│  S3/MinIO  │◀──┐   │
 └──────┬──────┘              └────────────┘   │   │
        │ avatar.uploaded / avatar.deleted     │   │
        ▼                                      │   │
 ┌──────────────────┐                    ┌─────┴───┴───┐
 │ RabbitMQ         │───────────────────▶│   worker    │
 │ avatars.exchange │                    │(cmd/worker) │
 └──────────────────┘                    └─────────────┘
```

**Загрузка.** Сервер проверяет формат по содержимому (JPEG, PNG, WebP) и
размер (до 10 МиБ), создаёт запись в состоянии `uploading`, кладёт оригинал в
S3, отмечает `uploaded` и публикует `avatar.uploaded`. Клиент сразу получает
`201` со статусом `processing`. Воркер создаёт миниатюры 100x100 и 300x300 в
формате оригинала и переводит обработку в `completed`.

**Удаление.** Сервер мягко удаляет запись (`deleted_at`) и публикует
`avatar.deleted` с ключами всех файлов; воркер удаляет их из S3.

**Выдача.** Готовый файл нужного формата отдаётся из S3 потоком. Другой
формат (`format=`) или ещё не созданная миниатюра строятся на лету. Ответы
кешируются: `ETag`, `Cache-Control: max-age=86400`, `304 Not Modified`.

**Надёжность.**
- Брокер: direct-обменник `avatars.exchange`, устойчивые очереди
  `avatars.uploaded` и `avatars.deleted`, сохраняемые сообщения, подтверждения
  публикации. Сообщение, которое обработать не удалось, через
  `avatars.dlx` попадает в очередь недоставленных `*.dlq`.
- Идемпотентность воркера: у каждого сообщения уникальный `MessageId`,
  обработанные запоминаются в `processed_messages`; перед работой проверяется
  состояние аватарки; ключи миниатюр детерминированы.
- Повторы: временные сбои (БД, S3, брокер) повторяются с экспоненциальной
  задержкой и разбросом (`internal/retry`); постоянные ошибки (битое
  изображение, нет оригинала) не повторяются.
- Сервер и воркер завершаются корректно по `SIGTERM`/`SIGINT`: дожидаются
  начатых запросов и обработок; прерванные сообщения возвращаются в очередь.
- Circuit breaker (`internal/circuitbreaker`, sony/gobreaker) вокруг PostgreSQL,
  S3 и публикации в RabbitMQ: после 5 инфраструктурных отказов подряд вызовы
  отклоняются мгновенно на 30s, затем пробуются снова. Бизнес-ошибки (нет
  аватарки, неверный формат) предохранитель не открывают; повторы брокера
  считаются одним отказом. Настройки: `CB_ENABLED`, `CB_FAILURE_THRESHOLD`,
  `CB_TIMEOUT`.
- Rate limiting (`go-chi/httprate`) на API: 100 запросов/минуту на IP и
  10 загрузок/минуту на `X-User-ID`; сверх лимита — `429` с `Retry-After`.
  Счётчики живут в памяти пода: при N репликах фактический лимит до N× больше
  (запросы распределяются между подами). Настройки: `RATE_LIMIT_REQUESTS`,
  `RATE_LIMIT_WINDOW`, `UPLOAD_RATE_LIMIT_REQUESTS`, `UPLOAD_RATE_LIMIT_WINDOW`
  (0 выключает). IP клиента — адрес соединения; за Ingress — `X-Forwarded-For`,
  но только если запрос пришёл из подсетей `TRUSTED_PROXIES` (pod CIDR кластера),
  иначе клиент обходил бы лимит подделкой заголовка.

### Размещение в Kubernetes

```
                 Ingress (nginx, тело ≤ 11m)
                      │
                      ▼
               Service: server ──▶ Deployment server ◀─ HPA (cpu/RAM)
                                        │
                     SQL / AMQP / S3    │ OTLP (трейсы, метрики, логи)
              ┌───────────┬─────────────┤
              ▼           ▼             ▼
        PostgreSQL    RabbitMQ       otel-collector
        (bitnami)     (bitnami)      ├─▶ Jaeger        (трейсы)
              ▲           │          ├─▶ Loki          (логи, чанки в MinIO)
              │           ▼          └─▶ :8889 ◀─ ServiceMonitor
              │     Deployment worker ◀─ HPA      Prometheus
              │     (consume, S3)                     │
              └───────────────────────────────────────┤
                                     Grafana ◀────────┘
                          (дашборды GophProfile, алерты, Explore)
```

NetworkPolicy разрешает server входящий трафик только от ingress-nginx, а
исходящий — только к PostgreSQL, RabbitMQ, MinIO, коллектору и DNS; worker
входящего трафика не принимает. Миграции выполняет Job-хук до раскатки подов.

## API

| Метод и путь | Описание |
|---|---|
| `POST /api/v1/avatars` | загрузка, `multipart/form-data`, поле `file` (или `image`), заголовок `X-User-ID` |
| `GET /api/v1/avatars/{id}` | изображение; `?size=100x100\|300x300\|original&format=jpeg\|png\|webp` |
| `GET /api/v1/avatars/{id}/metadata` | метаданные |
| `DELETE /api/v1/avatars/{id}` | удаление своей аватарки, заголовок `X-User-ID` |
| `GET /api/v1/users/{user_id}/avatar` | самая новая аватарка пользователя (те же параметры) |
| `DELETE /api/v1/users/{user_id}/avatar` | удаление самой новой аватарки, `X-User-ID` |
| `GET /api/v1/users/{user_id}/avatars` | список аватарок с метаданными |
| `GET /health` | `200`, если доступны БД, S3 и брокер, иначе `503` |
| `GET /web/upload`, `POST /web/upload` | форма загрузки и её отправка (переход в галерею) |
| `GET /web/gallery/{user_id}` | галерея |

Пример:

```sh
curl -H 'X-User-ID: alice' -F file=@avatar.png http://localhost:8080/api/v1/avatars
# {"id":"…","user_id":"alice","url":"/api/v1/avatars/…","status":"processing","created_at":"…"}

curl -o thumb.webp 'http://localhost:8080/api/v1/avatars/<id>?size=300x300&format=webp'
```

Ошибки возвращаются в JSON: `{"error": "...", "details": "..."}`
(`400`, `401` без `X-User-ID`, `403`, `404`, `413` с `max_size`, `429` при
превышении лимита частоты запросов).

Интерактивная документация: `/swagger/index.html` (OpenAPI 2.0). Спека
генерируется из аннотаций обработчиков: `make swagger` → `docs/swagger`.

## Настройка

Приоритет источников: переменная окружения → флаг → JSON-файл (`-c`/`CONFIG`)
→ значение по умолчанию. Секреты задаются только окружением или файлом.

| Окружение | Флаг | По умолчанию | Сервер | Воркер |
|---|---|---|:-:|:-:|
| `ADDRESS` | `-a, --address` | `localhost:8080` | ✓ | |
| `LOG_LEVEL` | `-l, --log-level` | `info` | ✓ | ✓ |
| `MAX_UPLOAD_SIZE` | `--max-upload-size` | `10485760` | ✓ | |
| `SHUTDOWN_TIMEOUT` | `--shutdown-timeout` | `15s` | ✓ | |
| `CONCURRENCY` | `--concurrency` | `4` | | ✓ |
| `MAX_RETRIES` | `--max-retries` | `5` | | ✓ |
| `S3_ENDPOINT` | `--s3-endpoint` | — | ✓ | ✓ |
| `S3_BUCKET` | `--s3-bucket` | `avatars` | ✓ | ✓ |
| `S3_USE_SSL` | `--s3-use-ssl` | `false` | ✓ | ✓ |
| `DATABASE_DSN` | — | — | ✓ | ✓ |
| `RABBITMQ_URL` | — | — | ✓ | ✓ |
| `S3_ACCESS_KEY`, `S3_SECRET_KEY` | — | — | ✓ | ✓ |
| `RATE_LIMIT_REQUESTS` | `--rate-limit-requests` | `100` | ✓ | |
| `RATE_LIMIT_WINDOW` | `--rate-limit-window` | `1m` | ✓ | |
| `UPLOAD_RATE_LIMIT_REQUESTS` | `--upload-rate-limit-requests` | `10` | ✓ | |
| `UPLOAD_RATE_LIMIT_WINDOW` | `--upload-rate-limit-window` | `1m` | ✓ | |
| `CB_ENABLED` | `--cb-enabled` | `true` | ✓ | ✓ |
| `CB_FAILURE_THRESHOLD` | `--cb-failure-threshold` | `5` | ✓ | ✓ |
| `CB_TIMEOUT` | `--cb-timeout` | `30s` | ✓ | ✓ |
| `TRUSTED_PROXIES` | `--trusted-proxies` | — | ✓ | |

Миграции применяются автоматически при старте сервера и воркера. Провести
миграцию отдельно можно командой `migrate` (её использует Helm-задание перед
установкой и обновлением): ей нужны только `DATABASE_DSN` и, необязательно,
`LOG_LEVEL`.

## Разработка

Go 1.26 и компилятор C (cgo нужен для кодирования WebP). Если `go` не в
`PATH`, передайте путь: `make test GO=/path/to/go`.

```sh
docker compose -f deploy/docker/docker-compose.yml up -d postgres rabbitmq minio   # только окружение
make build                                     # bin/server, bin/worker, bin/migrate
```

| Команда | Что делает |
|---|---|
| `make all` | `fmt`, `vet`, `lint`, `test` |
| `make test` | юнит-тесты с `-race` |
| `make test-integration` | интеграционные и сквозные тесты на testcontainers (нужен Docker) |
| `make cover` | покрытие юнит-тестами с порогом `COVER_MIN=50` |
| `make lint` / `make lint-strict` | мультичекер `cmd/staticlint` (strict — с shadow и fieldalignment) |
| `make golangci` | golangci-lint по `.golangci.yml` в Docker |
| `make mocks` | генерация моков mockery по `.mockery.yaml` |
| `make swagger` | генерирует OpenAPI-спеку из аннотаций в `docs/swagger` |

Структура:

```
cmd/server        HTTP-сервер (fx, graceful shutdown)
cmd/worker        воркер асинхронной обработки
cmd/migrate       мигратор базы данных (команда migrate)
cmd/staticlint    мультичекер статического анализа
internal/domain   модель: аватарка, статусы, события, ошибки
internal/service  бизнес-логика аватарок
internal/handler  REST API, веб-интерфейс, /health, middleware
internal/worker   обработчики событий
internal/repository  PostgreSQL
internal/storage  S3 (MinIO)
internal/broker   RabbitMQ: топология, публикация, потребление
internal/imageproc   форматы, проверка, миниатюры, перекодирование
internal/retry    повторы с экспоненциальной задержкой
internal/config, internal/logger
migrations        SQL-миграции (встроены в бинарники)
web               страница загрузки (GophProfileUI) и шаблоны галереи
tests/e2e         сквозные тесты
```

Образ MinIO: официальные `minio/minio` удалены с Docker Hub, поэтому
используется совместимая сборка из исходников `pgsty/minio`.

## Наблюдаемость

Стек поднимается вместе с сервисом (`make up`). Приложение
отправляет трейсы, метрики и логи по OTLP в OpenTelemetry Collector.
В Kubernetes тот же стек разворачивает чарт (см. «Деплой в Kubernetes»);
доступ к UI — через `kubectl port-forward`, готовые команды печатает
`helm get notes gophprofile`.

| Сервис | Адрес | Назначение |
|---|---|---|
| Grafana | http://localhost:3000 (admin/admin) | дашборды, алерты, поиск логов |
| Prometheus | http://localhost:9090 | метрики |
| Jaeger | http://localhost:16686 | трейсы и карта зависимостей |
| Loki | http://localhost:3100 | логи (в Grafana — источник Loki) |

**Трейсы.** Спаны HTTP, PostgreSQL, S3 и RabbitMQ; контекст передаётся в заголовках
сообщений, поэтому трейс продолжается в воркере. Клиентские спаны несут `peer.service`.

**Метрики** (в Prometheus имена получают суффиксы `_total`, `_seconds`, `_bytes`):

- HTTP: `http_server_request_duration_seconds_*` с метками `http_route` и `http_response_status_code`;
- бизнес: `avatars_uploads_total{status}`, `avatars_upload_duration_seconds{status}`,
  `avatars_deletes_total`, `avatars_processing_total{operation,status}`, `avatars_storage_bytes`
  (общий размер; `user_id` в метки не выносится из-за высокой кардинальности);
- инфраструктура: `db_client_connections_*`, `rabbitmq_queue_depth{queue}`, `rabbitmq_queue_consumers{queue}`;
- circuit breaker: `circuit_breaker_state{dependency}` (0 closed, 1 half-open, 2 open).

В Kubernetes метрики собирает Prometheus через ServiceMonitor с эндпоинта
`otel-collector:8889` (prometheus-exporter коллектора): приложение отдаёт
метрики OTLP-push'ем, отдельного `/metrics` у него нет.

**Логи.** JSON в stdout и OTLP в Loki. Записи, сделанные через `log.Ctx(ctx)`, содержат
`trace_id` и `span_id`; в Grafana поле `trace_id` ведёт в Jaeger.

**Дашборды** (`deploy/docker/grafana`, в чарте — `deploy/helm/gophprofile/files/grafana`,
папка GophProfile): Service Overview, RED, Resource Utilization, Business KPIs, Logs.
В Kubernetes они доставляются ConfigMap'ами с меткой `grafana_dashboard: "1"`,
источники Loki/Jaeger — ConfigMap'ом с меткой `grafana_datasource: "1"`.

**Алерты** (`deploy/docker/grafana`, Grafana Alerting): доля 5xx, p95,
глубина очереди, сообщения в DLQ, ошибки загрузки, ошибки в логах. Получатели
уведомлений не настроены — алерты видны в интерфейсе Grafana. В Kubernetes
правила монтируются из ConfigMap `gophprofile-alerting`; сработавшие алерты
видны также в Alertmanager.

**Связь логов с HTTP-запросом.** Лог воркера об обработке аватарки и лог
исходного HTTP-запроса несут один `trace_id` (разные `span_id`): контекст
передаётся через заголовки сообщения RabbitMQ. В Grafana на дашборде Logs
введите `trace_id` в поле «Поиск» — увидите записи сервера и воркера по одной
загрузке; ссылка `trace_id` ведёт в трейс Jaeger.
