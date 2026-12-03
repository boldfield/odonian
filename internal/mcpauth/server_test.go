package mcpauth

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func testConfig(t *testing.T) *Config {
	t.Helper()
	cfg, err := LoadConfig(envFrom(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func do(h http.Handler, method, path, host string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, body)
	req.Host = host
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHealthzAndNoRESTRoutes(t *testing.T) {
	cfg := testConfig(t)
	h := Wrap(cfg, NewMux(cfg, nil, nil))
	if rec := do(h, "GET", "/healthz", cfg.Host(), nil); rec.Code != 200 {
		t.Errorf("healthz = %d", rec.Code)
	}
	if rec := do(h, "GET", "/projects", cfg.Host(), nil); rec.Code != 404 {
		t.Errorf("/projects = %d", rec.Code)
	}
}

func TestWrongHost(t *testing.T) {
	cfg := testConfig(t)
	h := Wrap(cfg, NewMux(cfg, nil, nil))
	if rec := do(h, "GET", "/healthz", "evil.example", nil); rec.Code != 421 {
		t.Errorf("wrong host = %d", rec.Code)
	}
}

func TestHostMatchingNormalized(t *testing.T) {
	cfg := testConfig(t)
	h := Wrap(cfg, NewMux(cfg, nil, nil))
	for _, host := range []string{"ODONIAN-MCP.example.ts.net", "odonian-mcp.example.ts.net:443"} {
		if rec := do(h, "GET", "/healthz", host, nil); rec.Code != 200 {
			t.Errorf("host %q = %d", host, rec.Code)
		}
	}
}

func TestWrongHostCountsAgainstInFlightLimit(t *testing.T) {
	cfg := testConfig(t)
	release := make(chan struct{})
	started := make(chan struct{}, maxInFlight)
	h := Wrap(cfg, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-release
	}))
	var wg sync.WaitGroup
	for i := 0; i < maxInFlight; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); do(h, "GET", "/", cfg.Host(), nil) }()
	}
	for i := 0; i < maxInFlight; i++ {
		<-started
	}
	if rec := do(h, "GET", "/", "evil.example", nil); rec.Code != 503 {
		t.Errorf("wrong-host request at the cap = %d, want 503", rec.Code)
	}
	close(release)
	wg.Wait()
}

func TestBodyCap(t *testing.T) {
	cfg := testConfig(t)
	var readErr error
	h := Wrap(cfg, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, readErr = io.Copy(io.Discard, r.Body)
	}))
	do(h, "POST", "/x", cfg.Host(), strings.NewReader(strings.Repeat("a", maxBodyBytes+1)))
	if readErr == nil {
		t.Error("oversized body was not rejected")
	}
	readErr = nil
	do(h, "POST", "/x", cfg.Host(), strings.NewReader(strings.Repeat("a", maxBodyBytes)))
	if readErr != nil {
		t.Errorf("body at the cap rejected: %v", readErr)
	}
}

func TestInFlightLimit(t *testing.T) {
	cfg := testConfig(t)
	release := make(chan struct{})
	started := make(chan struct{}, maxInFlight)
	h := Wrap(cfg, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-release
	}))
	var wg sync.WaitGroup
	for i := 0; i < maxInFlight; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); do(h, "GET", "/", cfg.Host(), nil) }()
	}
	for i := 0; i < maxInFlight; i++ {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("handlers did not start")
		}
	}
	if rec := do(h, "GET", "/", cfg.Host(), nil); rec.Code != 503 {
		t.Errorf("17th request = %d", rec.Code)
	}
	close(release)
	wg.Wait()
	if rec := do(h, "GET", "/", cfg.Host(), nil); rec.Code != 200 {
		t.Errorf("after release = %d", rec.Code)
	}
}

func TestNewServerTimeouts(t *testing.T) {
	s := NewServer(testConfig(t), nil, nil)
	if s.ReadHeaderTimeout != 5*time.Second || s.ReadTimeout != 30*time.Second || s.WriteTimeout != 60*time.Second || s.IdleTimeout != 120*time.Second || s.Addr != ":8081" {
		t.Errorf("unexpected server %+v", s)
	}
}
