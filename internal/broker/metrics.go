package broker

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
)

// queuePollTimeout - предельное время опроса брокера: он не отвечает на
// QueueDeclarePassive при обрыве, поэтому ожидание ограничивается таймером.
const queuePollTimeout = 3 * time.Second

type queueStats struct {
	messages, consumers int
}

// queueStatsPoller опрашивает очереди в отдельной горутине; колбэк метрик
// только читает последние значения и не ждёт брокера.
type queueStatsPoller struct {
	client *Client
	queues []string

	mu    sync.RWMutex
	stats map[string]queueStats

	cancel context.CancelFunc
	done   chan struct{}
}

func (p *queueStatsPoller) snapshot() map[string]queueStats {
	p.mu.RLock()
	defer p.mu.RUnlock()

	out := make(map[string]queueStats, len(p.stats))
	for k, v := range p.stats {
		out[k] = v
	}

	return out
}

func (p *queueStatsPoller) run(ctx context.Context) {
	defer close(p.done)

	for {
		p.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(queuePollTimeout):
		}
	}
}

func (p *queueStatsPoller) poll(ctx context.Context) {
	stats := make(chan map[string]queueStats, 1)
	go func() { stats <- p.collect(ctx) }()

	select {
	case s := <-stats:
		if s != nil {
			p.mu.Lock()
			p.stats = s
			p.mu.Unlock()
		}
	case <-time.After(queuePollTimeout):
		p.client.log.Warn("опрос очередей не ответил вовремя")
	case <-ctx.Done():
	}
}

// collect открывает канал и читает состояние очередей. Возвращает nil, если
// опрос не удался: тогда сохраняется предыдущее значение.
func (p *queueStatsPoller) collect(ctx context.Context) map[string]queueStats {
	ch, err := p.client.channel()
	if err != nil {
		p.client.log.Warn("не удалось получить глубину очередей", zap.Error(err))
		return nil
	}
	defer func() { _ = ch.Close() }()

	out := make(map[string]queueStats, len(p.queues))
	for _, name := range p.queues {
		if ctx.Err() != nil {
			return nil
		}
		q, err := ch.QueueDeclarePassive(name, true, false, false, false, nil)
		if err != nil {
			// Ошибка закрывает канал: остальные очереди не опросить.
			p.client.log.Warn("не удалось получить состояние очереди", zap.String("queue", name), zap.Error(err))
			return nil
		}
		out[name] = queueStats{messages: q.Messages, consumers: q.Consumers}
	}

	return out
}

// RegisterQueueMetrics регистрирует gauge глубины очереди и числа потребителей
// для очередей событий и их очередей недоставленных сообщений. Возвращаемая
// функция отменяет регистрацию и останавливает опрос.
func (c *Client) RegisterQueueMetrics() (func() error, error) {
	meter := otel.Meter("gophprofile/broker")

	depth, err := meter.Int64ObservableGauge("rabbitmq.queue.depth",
		metric.WithDescription("Messages ready in the queue"))
	if err != nil {
		return nil, err
	}
	consumers, err := meter.Int64ObservableGauge("rabbitmq.queue.consumers",
		metric.WithDescription("Consumers of the queue"))
	if err != nil {
		return nil, err
	}

	queues := make([]string, 0, 2*len(bindings))
	for _, b := range bindings {
		queues = append(queues, b.queue, DeadLetterQueue(b.queue))
	}
	poller := &queueStatsPoller{client: c, queues: queues, done: make(chan struct{})}

	reg, err := meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		for name, s := range poller.snapshot() {
			attrs := metric.WithAttributes(attribute.String("queue", name))
			o.ObserveInt64(depth, int64(s.messages), attrs)
			o.ObserveInt64(consumers, int64(s.consumers), attrs)
		}
		return nil
	}, depth, consumers)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	poller.cancel = cancel
	go poller.run(ctx)

	return func() error {
		err := reg.Unregister()
		cancel()
		<-poller.done
		return err
	}, nil
}
