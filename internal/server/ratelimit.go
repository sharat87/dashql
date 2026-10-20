package server

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// rateLimiter is a fixed-window counter per key, in memory. It guards the
// endpoints that are public or cheap to abuse — password guessing on login,
// mail floods through forgot / resend-verification — with no external
// dependency and no persistence: a restart resets the counters, which is
// fine for a nuisance guard (the secrets behind these endpoints are 256-bit
// tokens and bcrypt hashes; the limiter only bounds cost and inbox noise).
//
// Keys are chosen by the caller (a client IP, an email, a user id). See
// clientIP for which address an IP-keyed limit counts.
type rateLimiter struct {
	limit  int
	window time.Duration

	mu      sync.Mutex
	buckets map[string]*rateBucket
}

type rateBucket struct {
	count int
	reset time.Time
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	return &rateLimiter{limit: limit, window: window, buckets: map[string]*rateBucket{}}
}

// allow records one hit for key and reports whether it is within the limit.
func (l *rateLimiter) allow(key string) bool {
	return l.allowAt(key, time.Now())
}

func (l *rateLimiter) allowAt(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Expired buckets are dropped lazily so the map stays bounded by the
	// number of distinct keys seen in one window.
	if len(l.buckets) > 4096 {
		for k, b := range l.buckets {
			if now.After(b.reset) {
				delete(l.buckets, k)
			}
		}
	}
	b := l.buckets[key]
	if b == nil || now.After(b.reset) {
		b = &rateBucket{reset: now.Add(l.window)}
		l.buckets[key] = b
	}
	b.count++
	return b.count <= l.limit
}

// clientIP is the address an IP-keyed limit counts: the first entry of
// X-Forwarded-For when it is an IP, else the peer address without the port.
//
// Production runs behind Railway's edge, where every request's peer is the
// proxy; counted by RemoteAddr, a per-IP limit would be one limit shared by
// everyone. Railway's edge drops whatever X-Forwarded-For a client sent and
// puts the connecting address first (X-Real-IP is not used: with Fastly in
// the path it holds Fastly's address). The trust is in that edge: reached
// directly, with no such proxy in front, a client can set the header and
// pick its own key, so each guess at a password could come from a new
// "address".
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		first, _, _ := strings.Cut(xff, ",")
		if ip := net.ParseIP(strings.TrimSpace(first)); ip != nil {
			return ip.String()
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// writeRateLimited answers a request that exceeded its limiter.
func writeRateLimited(w http.ResponseWriter) {
	writeJSONError(w, http.StatusTooManyRequests, "too many attempts; please wait a while and try again")
}
