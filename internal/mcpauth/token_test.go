package mcpauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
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
	cfg *Config
}

func newTokenEnv(t *testing.T) *tokenEnv {
	t.Helper()
	cfg := testConfig(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"), []string{"sonnet"}, store.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	mux := http.NewServeMux()
	RegisterToken(mux, cfg, s)
	return &tokenEnv{t: t, s: s, now: &now, h: mux, cfg: cfg}
}

// withSecondClient registers client "b" so a request can name a configured client that does not own the grant.
func (e *tokenEnv) withSecondClient() {
	e.cfg.Clients = append(e.cfg.Clients, Client{ClientID: "b", Name: "B", RedirectURIs: []string{"https://b.example/cb"}})
}

// failRevokeStore fails every grant revocation.
type failRevokeStore struct{ store.Store }

func (failRevokeStore) RevokeMCPGrant(context.Context, string, string) error {
	return errors.New("revoke failed")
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
	if got := errCode(t, e.form(code, map[string]string{"grant_type": "password"})); got != "unsupported_grant_type" {
		t.Errorf("grant type: %s", got)
	}
	for _, p := range []string{"code", "client_id", "code_verifier"} {
		if got := errCode(t, e.form(code, map[string]string{p: ""})); got != "invalid_request" {
			t.Errorf("missing %s: %s", p, got)
		}
	}
	cases := map[string]map[string]string{
		"unknown code":        {"code": "nope"},
		"wrong client":        {"client_id": "b"},
		"unregistered client": {"client_id": "c"},
		"wrong verifier":      {"code_verifier": strings.Repeat("x", 50)},
		"wrong resource":      {"resource": "https://other/mcp"},
		"wrong redirect":      {"redirect_uri": "https://a.example/other"},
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

// tokens redeems a fresh code and returns the resulting access and refresh tokens.
func (e *tokenEnv) tokens() (access, refresh string) {
	e.t.Helper()
	return decodeTokens(e.t, e.form(e.issue(), nil))
}

func (e *tokenEnv) refresh(token string, over map[string]string) *httptest.ResponseRecorder {
	v := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}, "client_id": {"a"}}
	for k, val := range over {
		if val == "" {
			v.Del(k)
		} else {
			v.Set(k, val)
		}
	}
	return e.post("application/x-www-form-urlencoded", v.Encode())
}

func decodeTokens(t *testing.T, rec *httptest.ResponseRecorder) (access, refresh string) {
	t.Helper()
	if rec.Code != 200 {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	var b map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	if b["token_type"] != "Bearer" || b["scope"] != "operator" || b["expires_in"] != float64(3600) {
		t.Errorf("body = %v", b)
	}
	return b["access_token"].(string), b["refresh_token"].(string)
}

func TestRefreshSuccess(t *testing.T) {
	e := newTokenEnv(t)
	oldAccess, oldRefresh := e.tokens()
	access, refresh := decodeTokens(t, e.refresh(oldRefresh, map[string]string{"resource": tokResource}))
	if access == oldAccess || refresh == oldRefresh || refresh == "" {
		t.Error("tokens were not replaced")
	}
	if _, err := e.s.LookupMCPAccessToken(context.Background(), access); err != nil {
		t.Errorf("new access token not accepted: %v", err)
	}
	// The new refresh token works; the old one does not.
	decodeTokens(t, e.refresh(refresh, nil))
	if got := errCode(t, e.refresh(oldRefresh, nil)); got != "invalid_grant" {
		t.Errorf("old refresh token: %s", got)
	}
}

func TestRefreshRefusals(t *testing.T) {
	e := newTokenEnv(t)
	e.withSecondClient()
	access, refresh := e.tokens()
	for _, p := range []string{"refresh_token", "client_id"} {
		if got := errCode(t, e.refresh(refresh, map[string]string{p: ""})); got != "invalid_request" {
			t.Errorf("missing %s: %s", p, got)
		}
	}
	cases := map[string]map[string]string{
		"unknown token":  {"refresh_token": "nope"},
		"access token":   {"refresh_token": access},
		"wrong client":   {"client_id": "b"},
		"wrong resource": {"resource": "https://other/mcp"},
	}
	for name, over := range cases {
		if got := errCode(t, e.refresh(refresh, over)); got != "invalid_grant" {
			t.Errorf("%s: %s", name, got)
		}
	}
	// Client no longer in the registry.
	saved := e.cfg.Clients
	e.cfg.Clients = nil
	if got := errCode(t, e.refresh(refresh, nil)); got != "invalid_grant" {
		t.Errorf("removed client: %s", got)
	}
	e.cfg.Clients = saved
	// None of the refusals used the token or revoked the grant.
	if _, err := e.s.LookupMCPAccessToken(context.Background(), access); err != nil {
		t.Errorf("grant was revoked by a refusal: %v", err)
	}
	decodeTokens(t, e.refresh(refresh, nil))
}

func TestRefreshRevokedGrant(t *testing.T) {
	e := newTokenEnv(t)
	_, refresh := e.tokens()
	grants, _ := e.s.ListMCPGrants(context.Background())
	if err := e.s.RevokeMCPGrant(context.Background(), grants[0].ID, "operator"); err != nil {
		t.Fatal(err)
	}
	if got := errCode(t, e.refresh(refresh, nil)); got != "invalid_grant" {
		t.Errorf("revoked grant: %s", got)
	}
}

func TestRefreshReplayRevokesGrant(t *testing.T) {
	e := newTokenEnv(t)
	_, refresh := e.tokens()
	newest, _ := decodeTokens(t, e.refresh(refresh, nil))
	if _, err := e.s.LookupMCPAccessToken(context.Background(), newest); err != nil {
		t.Fatal(err)
	}
	if got := errCode(t, e.refresh(refresh, nil)); got != "invalid_grant" {
		t.Errorf("replay: %s", got)
	}
	if _, err := e.s.LookupMCPAccessToken(context.Background(), newest); err != store.ErrMCPTokenNotFound {
		t.Errorf("newest access token after replay: %v", err)
	}
	grants, err := e.s.ListMCPGrants(context.Background())
	if err != nil || len(grants) != 1 || grants[0].RevokedReason != ReasonRefreshReplay {
		t.Errorf("grants = %+v, %v", grants, err)
	}
}

func TestRefreshWrongClientDoesNotRevoke(t *testing.T) {
	e := newTokenEnv(t)
	e.withSecondClient()
	_, refresh := e.tokens()
	// Even a used token presented by the wrong client must not revoke the grant.
	next, refresh2 := decodeTokens(t, e.refresh(refresh, nil))
	if got := errCode(t, e.refresh(refresh, map[string]string{"client_id": "b"})); got != "invalid_grant" {
		t.Errorf("wrong client: %s", got)
	}
	if _, err := e.s.LookupMCPAccessToken(context.Background(), next); err != nil {
		t.Errorf("grant revoked by wrong-client request: %v", err)
	}
	decodeTokens(t, e.refresh(refresh2, nil))
}

func TestRefreshUserRemovedFromAllowlist(t *testing.T) {
	e := newTokenEnv(t)
	_, refresh := e.tokens()
	e.cfg.GitHubUserIDs = []int64{456}
	if got := errCode(t, e.refresh(refresh, nil)); got != "invalid_grant" {
		t.Errorf("removed user: %s", got)
	}
}

func TestRefreshPastGrantEnd(t *testing.T) {
	e := newTokenEnv(t)
	_, refresh := e.tokens()
	*e.now = e.now.Add(store.MCPGrantLifetime + time.Minute)
	if got := errCode(t, e.refresh(refresh, nil)); got != "invalid_grant" {
		t.Errorf("past grant end: %s", got)
	}
}

func TestRefreshReplayRevokeFailureIsServerError(t *testing.T) {
	e := newTokenEnv(t)
	_, refresh := e.tokens()
	decodeTokens(t, e.refresh(refresh, nil))
	mux := http.NewServeMux()
	RegisterToken(mux, e.cfg, failRevokeStore{e.s})
	e.h = mux
	rec := e.refresh(refresh, nil)
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "server_error") {
		t.Errorf("replay with failed revoke: %d %s", rec.Code, rec.Body)
	}
}
