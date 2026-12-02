package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExecuteMCPGrantsList(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/mcp/grants" || r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Write([]byte(`[{"id":"g-1","github_user_id":42,"github_login":"octocat","client_id":"claude","resource":"r","created_at":"2026-06-05T21:00:00Z","last_refreshed_at":null,"expires_at":"2026-07-05T21:00:00Z","revoked_at":null,"revoked_reason":""}]`))
	}))
	defer server.Close()

	buf := &bytes.Buffer{}
	if err := executeMCP(context.Background(), server.URL, "test-token", false, []string{"grants", "list"}, buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"ID", "LOGIN", "GITHUB ID", "REVOKED", "g-1", "octocat", "42", "claude", "2026-07-05T21:00:00Z"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestExecuteMCPGrantsRevoke(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "DELETE" || r.URL.Path != "/mcp/grants/g-1" || r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Write([]byte(`{"id":"g-1","github_user_id":42,"github_login":"octocat","client_id":"claude","created_at":"a","last_refreshed_at":null,"expires_at":"b","revoked_at":"2026-06-06T00:00:00Z","revoked_reason":"operator"}`))
	}))
	defer server.Close()

	buf := &bytes.Buffer{}
	if err := executeMCP(context.Background(), server.URL, "test-token", false, []string{"grants", "revoke", "g-1"}, buf); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); !strings.Contains(out, "g-1") || !strings.Contains(out, "operator") {
		t.Errorf("unexpected output: %s", out)
	}
}

func TestExecuteMCPGrantsErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"nope"}`, http.StatusNotFound)
	}))
	defer server.Close()
	ctx := context.Background()
	if err := executeMCP(ctx, server.URL, "t", false, []string{"grants", "revoke", "x"}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("expected 404 error, got %v", err)
	}
	if err := executeMCP(ctx, server.URL, "t", false, []string{"grants", "revoke"}, &bytes.Buffer{}); err == nil {
		t.Error("expected usage error")
	}
	if err := executeMCP(ctx, "", "t", false, []string{"grants", "list"}, &bytes.Buffer{}); err == nil {
		t.Error("expected missing URL error")
	}
}
