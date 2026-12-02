package mcpauth

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newTestStore() (*PendingStore, *fakeClock) {
	c := &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	return NewPendingStore(c.Now), c
}

var testParams = PendingParams{ClientID: "c", RedirectURI: "https://x/cb", ClientState: "st", CodeChallenge: "ch", Resource: "https://m/mcp"}

func TestPendingCreateGet(t *testing.T) {
	s, _ := newTestStore()
	sid, err := s.Create(testParams)
	if err != nil {
		t.Fatal(err)
	}
	if len(sid) < 43 {
		t.Fatalf("session id too short: %d", len(sid))
	}
	p, ok := s.Get(sid)
	if !ok || p.ClientID != "c" || p.SessionID != sid || len(p.CSRFToken) < 43 || p.Consented {
		t.Fatalf("bad pending: %+v ok=%v", p, ok)
	}
	if _, ok := s.Get("nope"); ok {
		t.Fatal("unknown id found")
	}
}

func TestPendingExpiry(t *testing.T) {
	s, c := newTestStore()
	sid, _ := s.Create(testParams)
	c.Advance(10*time.Minute - time.Second)
	if _, ok := s.Get(sid); !ok {
		t.Fatal("expired too early")
	}
	c.Advance(time.Second)
	if _, ok := s.Get(sid); ok {
		t.Fatal("not expired at 10 minutes")
	}
}

func TestPendingEvictsExpiredOnCreateAndFull(t *testing.T) {
	s, c := newTestStore()
	for i := 0; i < maxPending; i++ {
		if _, err := s.Create(testParams); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Create(testParams); err != ErrPendingFull {
		t.Fatalf("want ErrPendingFull, got %v", err)
	}
	c.Advance(pendingTTL)
	if _, err := s.Create(testParams); err != nil {
		t.Fatalf("create after expiry: %v", err)
	}
	if n := len(s.bySession); n != 1 {
		t.Fatalf("expired not evicted: %d", n)
	}
}

func TestPendingTakeOnce(t *testing.T) {
	s, _ := newTestStore()
	sid, _ := s.Create(testParams)
	p, err := s.MarkConsented(sid)
	if err != nil || !p.Consented || len(p.UpstreamState) < 43 || len(p.UpstreamVerifier) < 43 {
		t.Fatalf("bad consent: %+v %v", p, err)
	}
	got, ok := s.TakeByUpstreamState(p.UpstreamState)
	if !ok || got.SessionID != sid || got.UpstreamVerifier != p.UpstreamVerifier {
		t.Fatalf("take failed: %+v", got)
	}
	if _, ok := s.TakeByUpstreamState(p.UpstreamState); ok {
		t.Fatal("taken twice")
	}
	if _, ok := s.Get(sid); ok {
		t.Fatal("still present after take")
	}
}

func TestPendingTakeRequiresConsent(t *testing.T) {
	s, _ := newTestStore()
	sid, _ := s.Create(testParams)
	if _, ok := s.TakeByUpstreamState(""); ok {
		t.Fatal("empty state matched")
	}
	if _, ok := s.Get(sid); !ok {
		t.Fatal("unconsented request lost")
	}
	p, _ := s.MarkConsented(sid)
	p2, _ := s.MarkConsented(sid)
	if p.UpstreamState == p2.UpstreamState {
		t.Fatal("state not fresh")
	}
	if _, ok := s.TakeByUpstreamState(p.UpstreamState); ok {
		t.Fatal("stale upstream state accepted")
	}
}

func TestPendingTakeExpired(t *testing.T) {
	s, c := newTestStore()
	sid, _ := s.Create(testParams)
	p, _ := s.MarkConsented(sid)
	c.Advance(pendingTTL)
	if _, ok := s.TakeByUpstreamState(p.UpstreamState); ok {
		t.Fatal("expired request taken")
	}
}

func TestPendingDelete(t *testing.T) {
	s, _ := newTestStore()
	sid, _ := s.Create(testParams)
	p, _ := s.MarkConsented(sid)
	s.Delete(sid)
	if _, ok := s.Get(sid); ok {
		t.Fatal("present after delete")
	}
	if _, ok := s.TakeByUpstreamState(p.UpstreamState); ok {
		t.Fatal("upstream index survived delete")
	}
}

func TestSessionCookieAttributes(t *testing.T) {
	rec := httptest.NewRecorder()
	SetSessionCookie(rec, "abc")
	got := rec.Header().Get("Set-Cookie")
	want := "__Host-odonian_oauth=abc; Path=/; Max-Age=600; HttpOnly; Secure; SameSite=Lax"
	if got != want {
		t.Fatalf("cookie\n got %q\nwant %q", got, want)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "abc"})
	if id, ok := SessionIDFromRequest(req); !ok || id != "abc" {
		t.Fatalf("read: %q %v", id, ok)
	}
	if _, ok := SessionIDFromRequest(httptest.NewRequest("GET", "/", nil)); ok {
		t.Fatal("cookie found on bare request")
	}
	rec = httptest.NewRecorder()
	ClearSessionCookie(rec)
	got = rec.Header().Get("Set-Cookie")
	want = "__Host-odonian_oauth=; Path=/; Max-Age=0; HttpOnly; Secure; SameSite=Lax"
	if got != want {
		t.Fatalf("clear\n got %q\nwant %q", got, want)
	}
}

func TestCSRFTokenValid(t *testing.T) {
	s, _ := newTestStore()
	sid, _ := s.Create(testParams)
	p, _ := s.Get(sid)
	if !CSRFTokenValid(p, p.CSRFToken) {
		t.Fatal("valid token rejected")
	}
	if CSRFTokenValid(p, "wrong") || CSRFTokenValid(p, "") || CSRFTokenValid(Pending{}, "") {
		t.Fatal("bad token accepted")
	}
}

func TestPendingConcurrent(t *testing.T) {
	s, _ := newTestStore()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				sid, err := s.Create(testParams)
				if err != nil {
					continue
				}
				s.Get(sid)
				p, err := s.MarkConsented(sid)
				if err != nil {
					continue
				}
				s.TakeByUpstreamState(p.UpstreamState)
				s.Delete(sid)
			}
		}()
	}
	wg.Wait()
}

func TestTakeForCallbackRefusesUnconsented(t *testing.T) {
	s, _ := newTestStore()
	sid, _ := s.Create(testParams)
	// An unconsented entry that nevertheless carries a known upstream state.
	s.mu.Lock()
	s.bySession[sid].UpstreamState = "known-state"
	s.mu.Unlock()
	if _, ok := s.TakeForCallback(sid, "known-state"); ok {
		t.Fatal("unconsented request was taken")
	}
	if _, ok := s.Get(sid); !ok {
		t.Fatal("unconsented request was consumed by refused take")
	}
	p, err := s.MarkConsented(sid)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.TakeForCallback(sid, p.UpstreamState); !ok {
		t.Fatal("request not completable after consent")
	}
}
