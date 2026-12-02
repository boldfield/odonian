package mcpauth

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestCallerAddr(t *testing.T) {
	tests := []struct {
		name   string
		trust  bool
		remote string
		xff    []string
		want   string
	}{
		{"trust off forged header", false, "192.0.2.1:1234", []string{"203.0.113.9"}, "192.0.2.1"},
		{"trust on one entry", true, "192.0.2.1:1234", []string{"203.0.113.9"}, "203.0.113.9"},
		{"several entries", true, "192.0.2.1:1234", []string{"6.6.6.6, 198.51.100.2 , 203.0.113.9"}, "203.0.113.9"},
		{"entry with port", true, "192.0.2.1:1234", []string{"6.6.6.6, 203.0.113.9:5555"}, "203.0.113.9"},
		{"ipv6 entry", true, "192.0.2.1:1234", []string{"2001:db8::1"}, "2001:db8::1"},
		{"ipv6 entry with port", true, "192.0.2.1:1234", []string{"[2001:db8::1]:443"}, "2001:db8::1"},
		{"non-ip last entry", true, "192.0.2.1:1234", []string{"203.0.113.9, unknown"}, "192.0.2.1"},
		{"repeated lines", true, "192.0.2.1:1234", []string{"6.6.6.6", "203.0.113.9"}, "203.0.113.9"},
		{"no header", true, "192.0.2.1:1234", nil, "192.0.2.1"},
		{"ipv6 remote", false, "[2001:db8::2]:80", nil, "2001:db8::2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = tc.remote
			for _, v := range tc.xff {
				r.Header.Add("X-Forwarded-For", v)
			}
			if got := callerAddr(r, tc.trust); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLimitByAddr(t *testing.T) {
	l := newAddrLimiter()
	h := limitByAddr(&Config{}, l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	do := func(remote string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/oauth/token", nil)
		r.RemoteAddr = remote
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for i := 1; i <= 30; i++ {
		if w := do("192.0.2.1:1"); w.Code != 200 {
			t.Fatalf("request %d: %d", i, w.Code)
		}
	}
	w := do("192.0.2.1:2")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("31st: %d", w.Code)
	}
	if n, err := strconv.Atoi(w.Header().Get("Retry-After")); err != nil || n < 1 {
		t.Fatalf("Retry-After = %q", w.Header().Get("Retry-After"))
	}
	if w := do("192.0.2.2:1"); w.Code != 200 {
		t.Fatalf("other address: %d", w.Code)
	}
}

func TestAddrLimiterWindowResets(t *testing.T) {
	l := newAddrLimiter()
	now := time.Now()
	l.now = func() time.Time { return now }
	for i := 0; i < 30; i++ {
		l.allow("a")
	}
	if ok, _ := l.allow("a"); ok {
		t.Fatal("expected limit")
	}
	now = now.Add(time.Minute)
	if ok, _ := l.allow("a"); !ok {
		t.Fatal("window should have reset")
	}
}

func TestAddrLimiterBounded(t *testing.T) {
	l := newAddrLimiter()
	l.maxAddr = 50
	now := time.Now()
	l.now = func() time.Time { return now }
	for i := 0; i < 500; i++ {
		now = now.Add(time.Millisecond)
		l.allow("addr" + strconv.Itoa(i))
		if len(l.entries) > l.maxAddr {
			t.Fatalf("entries = %d > %d", len(l.entries), l.maxAddr)
		}
	}
	if _, ok := l.entries["addr0"]; ok {
		t.Fatal("oldest entry should have been replaced")
	}
	if _, ok := l.entries["addr499"]; !ok {
		t.Fatal("newest entry missing")
	}
}
