package handler

import (
	"fmt"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/httprate"
)

// rateLimiter ограничивает частоту запросов по ключу keyFunc скользящим окном.
// requests <= 0 отключает лимит. Превышение отвечает 429 с Retry-After и телом
// в формате ошибок API.
func rateLimiter(requests int, window time.Duration, keyFunc httprate.KeyFunc) func(http.Handler) http.Handler {
	if requests <= 0 {
		return func(next http.Handler) http.Handler { return next }
	}

	retryAfter := strconv.Itoa(int(math.Ceil(window.Seconds())))

	return httprate.LimitBy(requests, window, keyFunc,
		httprate.WithLimitHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", retryAfter)
			writeError(w, http.StatusTooManyRequests, "Too many requests", "Rate limit exceeded, try again later")
		})),
	)
}

// clientIPKey - ключ лимита по IP клиента. При прямом доступе это адрес
// соединения; за доверенным прокси, который перезаписывает X-Forwarded-For,
// первый адрес заголовка. Заголовки из остальных источников игнорируются:
// иначе клиент обходит лимит, подделав X-Forwarded-For.
func clientIPKey(trusted []*net.IPNet) httprate.KeyFunc {
	return func(r *http.Request) (string, error) {
		remote := remoteIP(r)
		if isTrustedProxy(trusted, remote) {
			if client, _, _ := strings.Cut(r.Header.Get("X-Forwarded-For"), ","); client != "" {
				return strings.TrimSpace(client), nil
			}
		}

		return remote, nil
	}
}

// uploadKey - ключ лимита загрузок: идентификатор пользователя, а при его
// отсутствии - IP клиента по правилам clientIPKey.
func uploadKey(ipKey httprate.KeyFunc) httprate.KeyFunc {
	return func(r *http.Request) (string, error) {
		if id := r.Header.Get(HeaderUserID); id != "" {
			return id, nil
		}

		return ipKey(r)
	}
}

// ParseTrustedProxies разбирает список подсетей доверенных прокси (CIDR через
// запятую). Пустая строка - пустой список: заголовки не доверяются никому.
func ParseTrustedProxies(raw string) ([]*net.IPNet, error) {
	var networks []*net.IPNet
	for _, cidr := range strings.Split(raw, ",") {
		cidr = strings.TrimSpace(cidr)
		if cidr == "" {
			continue
		}
		_, network, err := net.ParseCIDR(cidr)
		if err != nil {
			return nil, fmt.Errorf("некорректная подсеть доверенных прокси %q: %w", cidr, err)
		}
		networks = append(networks, network)
	}

	return networks, nil
}

// remoteIP возвращает IP адреса соединения без порта.
func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}

	return host
}

// isTrustedProxy сообщает, что адрес относится к одной из доверенных подсетей.
func isTrustedProxy(trusted []*net.IPNet, addr string) bool {
	ip := net.ParseIP(addr)
	if ip == nil {
		return false
	}
	for _, network := range trusted {
		if network.Contains(ip) {
			return true
		}
	}

	return false
}
