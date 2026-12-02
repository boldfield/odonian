package mcpauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/boldfield/odonian/internal/store"
)

const (
	tokVerifier = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUV0123456789"
	tokResource = "https://odonian-mcp.example.ts.net/mcp"
	tokRedirect = "https://a.example/cb"
)

type tokenEnv struct {
	t   *testing.T
	s   store.Store
	now *time.Time
	h   http.Handler
}

func newTokenEnv(t *testing.T) *tokenEnv {
	t.Helper()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"), []string{"sonnet"}, store.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	mux := http.NewServeMux()
	RegisterToken(mux, s)
	return &tokenEnv{t: t, s: s, now: &now, h: mux}
}

func (e *tokenEnv) issue() string {
	sum := sha256.Sum256([]byte(tokVerifier))
	code, err := e.s.IssueMCPAuthCode(context.Background(), store.MCPAuthCodeParams{
		ClientID: "a", RedirectURI: tokRedirect, Resource: tokResource,
		CodeChallenge: base64.RawURLEncoding.EncodeToString(sum[:]), GitHubUserID: 123, GitHubLogin: "me",
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return code
}

func (e *tokenEnv) post(ct, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/oauth/token", strings.NewReader(body))
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e *tokenEnv) form(code string, over map[string]string) *httptest.ResponseRecorder {
	v := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {"a"}, "code_verifier": {tokVerifier},
		"resource": {tokResource}, "redirect_uri": {tokRedirect}}
	for k, val := range over {
		if val == "" {
			v.Del(k)
		} else {
			v.Set(k, val)
		}
	}
	return e.post("application/x-www-form-urlencoded", v.Encode())
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if rec.Code != 400 {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q on error", rec.Header().Get("Cache-Control"))
	}
	var b map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	if b["error_description"] == "" {
		t.Error("missing error_description")
	}
	return b["error"]
}

func TestTokenSuccess(t *testing.T) {
	e := newTokenEnv(t)
	rec := e.form(e.issue(), nil)
	if rec.Code != 200 {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
	var b map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	if b["token_type"] != "Bearer" || b["scope"] != "operator" || b["expires_in"] != float64(3600) ||
		b["access_token"] == "" || b["refresh_token"] == "" {
		t.Errorf("body = %v", b)
	}
	if _, err := e.s.LookupMCPAccessToken(context.Background(), b["access_token"].(string)); err != nil {
		t.Errorf("access token not accepted: %v", err)
	}
}

func TestTokenSuccessWithoutOptionalParams(t *testing.T) {
	e := newTokenEnv(t)
	if rec := e.form(e.issue(), map[string]string{"resource": "", "redirect_uri": ""}); rec.Code != 200 {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
}

func TestTokenIgnoresClientSecret(t *testing.T) {
	e := newTokenEnv(t)
	if rec := e.form(e.issue(), map[string]string{"client_secret": "whatever"}); rec.Code != 200 {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
}

func TestTokenRefusals(t *testing.T) {
	e := newTokenEnv(t)
	code := e.issue()
	if got := errCode(t, e.post("application/json", `{}`)); got != "invalid_request" {
		t.Errorf("wrong content type: %s", got)
	}
	if got := errCode(t, e.post("", "grant_type=authorization_code")); got != "invalid_request" {
		t.Errorf("no content type: %s", got)
	}
	rep := "grant_type=authorization_code&code=" + code + "&code=" + code + "&client_id=a&code_verifier=" + tokVerifier
	if got := errCode(t, e.post("application/x-www-form-urlencoded", rep)); got != "invalid_request" {
		t.Errorf("repeated: %s", got)
	}
	if got := errCode(t, e.form(code, map[string]string{"grant_type": "refresh_token"})); got != "unsupported_grant_type" {
		t.Errorf("grant type: %s", got)
	}
	for _, p := range []string{"code", "client_id", "code_verifier"} {
		if got := errCode(t, e.form(code, map[string]string{p: ""})); got != "invalid_request" {
			t.Errorf("missing %s: %s", p, got)
		}
	}
	cases := map[string]map[string]string{
		"unknown code":   {"code": "nope"},
		"wrong client":   {"client_id": "b"},
		"wrong verifier": {"code_verifier": strings.Repeat("x", 50)},
		"wrong resource": {"resource": "https://other/mcp"},
		"wrong redirect": {"redirect_uri": "https://a.example/other"},
	}
	for name, over := range cases {
		if got := errCode(t, e.form(code, over)); got != "invalid_grant" {
			t.Errorf("%s: %s", name, got)
		}
	}
	// None of the refusals above consumed the code.
	if rec := e.form(code, nil); rec.Code != 200 {
		t.Fatalf("rightful redemption after refusals = %d %s", rec.Code, rec.Body)
	}
}

func TestTokenExpiredCode(t *testing.T) {
	e := newTokenEnv(t)
	code := e.issue()
	*e.now = e.now.Add(2 * time.Minute)
	if got := errCode(t, e.form(code, nil)); got != "invalid_grant" {
		t.Errorf("expired: %s", got)
	}
}

func TestTokenReplayRevokesGrant(t *testing.T) {
	e := newTokenEnv(t)
	code := e.issue()
	first := e.form(code, nil)
	if first.Code != 200 {
		t.Fatalf("first = %d", first.Code)
	}
	var b map[string]any
	_ = json.Unmarshal(first.Body.Bytes(), &b)
	at := b["access_token"].(string)
	if _, err := e.s.LookupMCPAccessToken(context.Background(), at); err != nil {
		t.Fatal(err)
	}
	if got := errCode(t, e.form(code, nil)); got != "invalid_grant" {
		t.Errorf("replay: %s", got)
	}
	if _, err := e.s.LookupMCPAccessToken(context.Background(), at); err == nil {
		t.Error("access token still accepted after code replay")
	}
	grants, err := e.s.ListMCPGrants(context.Background())
	if err != nil || len(grants) != 1 || grants[0].RevokedReason != ReasonCodeReplay {
		t.Errorf("grants = %+v, %v", grants, err)
	}
}

func TestTokenReplayWithWrongVerifierDoesNotRevoke(t *testing.T) {
	e := newTokenEnv(t)
	code := e.issue()
	e.form(code, nil)
	errCode(t, e.form(code, map[string]string{"code_verifier": strings.Repeat("y", 50)}))
	grants, _ := e.s.ListMCPGrants(context.Background())
	if len(grants) != 1 || grants[0].RevokedAt != nil {
		t.Errorf("grant revoked by a request that failed PKCE: %+v", grants)
	}
}

func TestTokenReplayAfterExpiryRevokesGrant(t *testing.T) {
	e := newTokenEnv(t)
	code := e.issue()
	if rec := e.form(code, nil); rec.Code != 200 {
		t.Fatalf("first = %d", rec.Code)
	}
	*e.now = e.now.Add(2 * time.Minute)
	if got := errCode(t, e.form(code, nil)); got != "invalid_grant" {
		t.Errorf("replay after expiry: %s", got)
	}
	grants, err := e.s.ListMCPGrants(context.Background())
	if err != nil || len(grants) != 1 || grants[0].RevokedReason != ReasonCodeReplay {
		t.Errorf("grants = %+v, %v", grants, err)
	}
}

func TestTokenThroughProductionServer(t *testing.T) {
	cfg := testConfig(t)
	e := newTokenEnv(t)
	h := NewServer(cfg, e.s, nil).Handler
	code := e.issue()
	v := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {"a"}, "code_verifier": {tokVerifier}}
	req := func(host string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/oauth/token", strings.NewReader(v.Encode()))
		r.Host = host
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	if rec := req("evil.example"); rec.Code != 421 {
		t.Errorf("wrong host = %d", rec.Code)
	}
	if rec := req(cfg.Host()); rec.Code != 200 {
		t.Errorf("token via NewServer = %d %s", rec.Code, rec.Body)
	}
}
