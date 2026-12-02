package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/boldfield/odonian/internal/api"
	"github.com/boldfield/odonian/internal/mcpauth"
	"github.com/boldfield/odonian/internal/store"
)

func get(t *testing.T, url, host string) (int, string) {
	t.Helper()
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestMCPAndRESTListenersAreIsolated(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "iso.db"), []string{"haiku"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	rest := httptest.NewServer(api.New(s, "tok", 5*time.Minute, 5, nil, nil, 999999, false, 500, nil).Handler())
	t.Cleanup(rest.Close)

	cfg, err := mcpauth.LoadConfig(func(k string) string {
		return map[string]string{
			mcpauth.EnvAddr:           ":0",
			mcpauth.EnvPublicURL:      "https://mcp.example.ts.net",
			mcpauth.EnvGitHubClientID: "cid",
			mcpauth.EnvGitHubSecret:   "secret",
			mcpauth.EnvGitHubUserIDs:  "1",
			mcpauth.EnvClients:        `[{"client_id":"a","redirect_uris":["https://a/cb"]}]`,
		}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	mcp := httptest.NewServer(mcpauth.NewServer(cfg, s, nil).Handler)
	t.Cleanup(mcp.Close)

	// REST routes are not reachable on the MCP listener, and need no token to be refused.
	if code, _ := get(t, mcp.URL+"/projects", cfg.Host()); code != 404 {
		t.Errorf("MCP GET /projects = %d, want 404", code)
	}
	if code, _ := get(t, rest.URL+"/projects", ""); code != 401 {
		t.Errorf("REST GET /projects = %d, want 401", code)
	}
	// MCP /healthz answers without a token and differs from REST's.
	code, mcpBody := get(t, mcp.URL+"/healthz", cfg.Host())
	if code != 200 {
		t.Errorf("MCP /healthz = %d", code)
	}
	code, restBody := get(t, rest.URL+"/healthz", "")
	if code != 200 {
		t.Errorf("REST /healthz = %d", code)
	}
	if mcpBody == restBody {
		t.Errorf("both listeners serve the same /healthz body %q", mcpBody)
	}
	// Only the MCP listener enforces the Host check.
	if code, _ := get(t, mcp.URL+"/healthz", "evil.example"); code != 421 {
		t.Errorf("MCP wrong host = %d, want 421", code)
	}
	if code, _ := get(t, rest.URL+"/healthz", "evil.example"); code != 200 {
		t.Errorf("REST wrong host = %d, want 200", code)
	}
}

func TestMCPRefusesStaticToken(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "st.db"), []string{"haiku"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	const static = "tok"
	rest := httptest.NewServer(api.New(s, static, 5*time.Minute, 5, nil, nil, 999999, false, 500, nil).Handler())
	t.Cleanup(rest.Close)
	cfg, err := mcpauth.LoadConfig(func(k string) string {
		return map[string]string{
			mcpauth.EnvAddr:           ":0",
			mcpauth.EnvPublicURL:      "https://mcp.example.ts.net",
			mcpauth.EnvGitHubClientID: "cid",
			mcpauth.EnvGitHubSecret:   "secret",
			mcpauth.EnvGitHubUserIDs:  "1",
			mcpauth.EnvClients:        `[{"client_id":"a","redirect_uris":["https://a/cb"]}]`,
		}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	mcp := httptest.NewServer(mcpauth.NewServer(cfg, s, nil).Handler)
	t.Cleanup(mcp.Close)

	// The same bearer the REST side accepts is refused on /mcp.
	for _, base := range []string{rest.URL} {
		req, _ := http.NewRequest("GET", base+"/projects", nil)
		req.Header.Set("Authorization", "Bearer "+static)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("REST rejects the static token: %d", resp.StatusCode)
		}
	}
	req, _ := http.NewRequest("POST", mcp.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Host = cfg.Host()
	req.Header.Set("Authorization", "Bearer "+static)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	want := `Bearer resource_metadata="` + cfg.Issuer() + `/.well-known/oauth-protected-resource/mcp"`
	if resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") != want {
		t.Errorf("static token on /mcp = %d %q, want 401 %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"), want)
	}
}
