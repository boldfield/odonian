package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/boldfield/odonian/internal/store"
)

func setupMCPGrantServer(t *testing.T) (*Server, string) {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "mcp.db"), defaultTestAllowedModels())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	g, err := s.CreateMCPGrant(context.Background(), 42, "octocat", "claude", "https://mcp.example.com/mcp")
	if err != nil {
		t.Fatalf("create grant: %v", err)
	}
	if _, _, err := s.IssueMCPAccessToken(context.Background(), g.ID); err != nil {
		t.Fatalf("issue token: %v", err)
	}
	return New(s, "test-token", 5*time.Minute, 5, nil, nil, 999999, false, 500, nil), g.ID
}

func mcpDo(server *Server, method, path, auth string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)
	return w
}

func TestMCPGrantsListAndRevoke(t *testing.T) {
	server, id := setupMCPGrantServer(t)

	w := mcpDo(server, "GET", "/mcp/grants", "Bearer test-token")
	if w.Code != http.StatusOK {
		t.Fatalf("list status %d: %s", w.Code, w.Body)
	}
	var list []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0]["id"] != id || list[0]["github_login"] != "octocat" || list[0]["revoked_at"] != nil {
		t.Fatalf("unexpected list: %s", w.Body)
	}
	for _, g := range list {
		for k := range g {
			lk := strings.ToLower(k)
			if strings.Contains(lk, "token") || strings.Contains(lk, "hash") || strings.Contains(lk, "secret") {
				t.Errorf("grant JSON has field %q", k)
			}
		}
	}

	w = mcpDo(server, "DELETE", "/mcp/grants/"+id, "Bearer test-token")
	if w.Code != http.StatusOK {
		t.Fatalf("revoke status %d: %s", w.Code, w.Body)
	}
	var g map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &g); err != nil {
		t.Fatal(err)
	}
	if g["id"] != id || g["revoked_reason"] != "operator" || g["revoked_at"] == nil {
		t.Fatalf("unexpected revoked grant: %s", w.Body)
	}
}

func TestMCPGrantsListEmpty(t *testing.T) {
	server := setupTestServer(t, "test-token")
	w := mcpDo(server, "GET", "/mcp/grants", "Bearer test-token")
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("got %d %q", w.Code, w.Body)
	}
}

func TestMCPGrantsRevokeUnknown(t *testing.T) {
	server, _ := setupMCPGrantServer(t)
	w := mcpDo(server, "DELETE", "/mcp/grants/nope", "Bearer test-token")
	if w.Code != http.StatusNotFound {
		t.Fatalf("got %d: %s", w.Code, w.Body)
	}
}

func TestMCPGrantsRequireAuth(t *testing.T) {
	server, id := setupMCPGrantServer(t)
	for _, r := range [][2]string{{"GET", "/mcp/grants"}, {"DELETE", "/mcp/grants/" + id}} {
		for _, auth := range []string{"", "Bearer wrong"} {
			if w := mcpDo(server, r[0], r[1], auth); w.Code != http.StatusUnauthorized {
				t.Errorf("%s %s auth %q: got %d", r[0], r[1], auth, w.Code)
			}
		}
	}
}
