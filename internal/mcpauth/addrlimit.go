package mcpauth

import (
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	addrLimitRequests = 30
	addrLimitWindow   = time.Minute
	addrLimitMaxAddrs = 10000
)

type addrEntry struct {
	windowStart time.Time
	lastSeen    time.Time
	count       int
}

// addrLimiter is a bounded per-address fixed-window rate limiter. Entries idle for a
// full window expire; when the table is full the least recently seen entry is replaced.
type addrLimiter struct {
	limit   int
	window  time.Duration
	maxAddr int
	now     func() time.Time

	mu      sync.Mutex
	entries map[string]*addrEntry
}

func newAddrLimiter() *addrLimiter {
	return &addrLimiter{
		limit:   addrLimitRequests,
		window:  addrLimitWindow,
		maxAddr: addrLimitMaxAddrs,
		now:     time.Now,
		entries: make(map[string]*addrEntry),
	}
}

// allow records a request from addr. When it is over the limit it returns false and the
// time to wait.
func (l *addrLimiter) allow(addr string) (bool, time.Duration) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[addr]
	if ok && now.Sub(e.lastSeen) >= l.window {
		delete(l.entries, addr)
		ok = false
	}
	if !ok {
		if len(l.entries) >= l.maxAddr {
			l.evict(now)
		}
		e = &addrEntry{windowStart: now}
		l.entries[addr] = e
	}
	e.lastSeen = now
	if now.Sub(e.windowStart) >= l.window {
		e.windowStart = now
		e.count = 0
	}
	if e.count >= l.limit {
		return false, e.windowStart.Add(l.window).Sub(now)
	}
	e.count++
	return true, 0
}

// evict frees at least one slot: it drops every expired entry, or if none is expired the
// oldest idle one.
func (l *addrLimiter) evict(now time.Time) {
	var oldestKey string
	var oldest time.Time
	first := true
	for k, e := range l.entries {
		if now.Sub(e.lastSeen) >= l.window {
			delete(l.entries, k)
			continue
		}
		if first || e.lastSeen.Before(oldest) {
			oldestKey, oldest, first = k, e.lastSeen, false
		}
	}
	if len(l.entries) >= l.maxAddr && !first {
		delete(l.entries, oldestKey)
	}
}

// callerAddr returns the address a request is rate limited under: the remote address
// without its port, or with trust the last X-Forwarded-For entry when it is an IP.
func callerAddr(r *http.Request, trustForwardedFor bool) string {
	if trustForwardedFor {
		// Repeated field lines are one comma-joined list; Get would return only the first.
		if xff := strings.Join(r.Header.Values("X-Forwarded-For"), ","); xff != "" {
			last := strings.TrimSpace(xff[strings.LastIndex(xff, ",")+1:])
			if ip := parseIP(last); ip != "" {
				return ip
			}
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// parseIP accepts an IP with an optional port, bracketed or not for IPv6, and returns the
// bare IP, or "" if s is not one.
func parseIP(s string) string {
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	if ip := net.ParseIP(s); ip != nil {
		return ip.String()
	}
	return ""
}

// limitByAddr rejects requests over l's per-address limit with 429 and Retry-After.
func limitByAddr(cfg *Config, l *addrLimiter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok, wait := l.allow(callerAddr(r, cfg.TrustForwardedFor))
		if !ok {
			secs := int((wait + time.Second - 1) / time.Second)
			if secs < 1 {
				secs = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			http.Error(w, "too many requests", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}
