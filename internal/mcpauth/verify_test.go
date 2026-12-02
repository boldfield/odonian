package mcpauth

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

const whoamiCall = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whoami","arguments":{}}}`

type verifyEnv struct {
	cfg  *Config
	st   store.Store
	skew *time.Duration
	h    http.Handler
}

func newVerifyEnv(t *testing.T) *verifyEnv {
	t.Helper()
	skew := new(time.Duration)
	st, err := store.Open(filepath.Join(t.TempDir(), "v.db"), []string{"haiku", "sonnet", "opus"},
		store.WithClock(func() time.Time { return time.Now().Add(*skew) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := testConfig(t)
	return &verifyEnv{cfg: cfg, st: st, skew: skew, h: Wrap(cfg, NewMux(cfg, st, nil))}
}

func (e *verifyEnv) token(t *testing.T, user int64, resource string) (grantID, tok string) {
	t.Helper()
	g, err := e.st.CreateMCPGrant(context.Background(), user, "octo", "c1", resource)
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err = e.st.IssueMCPAccessToken(context.Background(), g.ID)
	if err != nil {
		t.Fatal(err)
	}
	return g.ID, tok
}

func (e *verifyEnv) call(auth string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(whoamiCall))
	req.Host = e.cfg.Host()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e *verifyEnv) want401(t *testing.T, name, auth string) {
	t.Helper()
	rec := e.call(auth, nil)
	if rec.Code != 401 {
		t.Errorf("%s: status %d, want 401: %s", name, rec.Code, rec.Body)
	}
	want := `Bearer resource_metadata="` + e.cfg.Issuer() + `/.well-known/oauth-protected-resource/mcp"`
	if got := rec.Header().Get("WWW-Authenticate"); got != want {
		t.Errorf("%s: WWW-Authenticate = %q, want %q", name, got, want)
	}
}

func TestWhoami(t *testing.T) {
	e := newVerifyEnv(t)
	_, tok := e.token(t, 123, e.cfg.ResourceURL())
	rec := e.call("Bearer "+tok, nil)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var resp struct {
		Result struct {
			StructuredContent struct {
				Login string `json:"login"`
				ID    int64  `json:"id"`
			} `json:"structuredContent"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	if sc := resp.Result.StructuredContent; resp.Result.IsError || sc.Login != "octo" || sc.ID != 123 {
		t.Errorf("whoami = %s", rec.Body)
	}
}

func TestMCPRefusals(t *testing.T) {
	e := newVerifyEnv(t)
	e.want401(t, "no token", "")
	e.want401(t, "malformed", "Bearer")
	e.want401(t, "unknown", "Bearer nope")

	gid, tok := e.token(t, 123, e.cfg.ResourceURL())
	if rec := e.call("Bearer "+tok, nil); rec.Code != 200 {
		t.Fatalf("valid token = %d", rec.Code)
	}
	if err := e.st.RevokeMCPGrant(context.Background(), gid, "test"); err != nil {
		t.Fatal(err)
	}
	e.want401(t, "revoked grant", "Bearer "+tok)

	_, tok2 := e.token(t, 123, e.cfg.ResourceURL())
	*e.skew = 2 * time.Hour
	e.want401(t, "expired", "Bearer "+tok2)
}

func TestMCPRefreshTokenRefused(t *testing.T) {
	e := newVerifyEnv(t)
	ctx := context.Background()
	code, err := e.st.IssueMCPAuthCode(ctx, store.MCPAuthCodeParams{
		ClientID: "c1", RedirectURI: "https://a/cb", CodeChallenge: "x",
		Resource: e.cfg.ResourceURL(), GitHubUserID: 123, GitHubLogin: "octo"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.st.RedeemMCPAuthCode(ctx, code)
	if err != nil || res.RefreshToken == "" {
		t.Fatalf("redeem: %v %+v", err, res)
	}
	// The grant's access token works; its refresh token never does.
	if rec := e.call("Bearer "+res.AccessToken, nil); rec.Code != 200 {
		t.Fatalf("access token = %d", rec.Code)
	}
	e.want401(t, "refresh token", "Bearer "+res.RefreshToken)
}

func TestMCPAllowlistRechecked(t *testing.T) {
	e := newVerifyEnv(t)
	_, tok := e.token(t, 123, e.cfg.ResourceURL())
	if rec := e.call("Bearer "+tok, nil); rec.Code != 200 {
		t.Fatalf("before = %d", rec.Code)
	}
	e.cfg.GitHubUserIDs = []int64{456}
	e.want401(t, "removed from allowlist", "Bearer "+tok)
}

func TestMCPWrongResource(t *testing.T) {
	e := newVerifyEnv(t)
	_, tok := e.token(t, 123, "https://other.example/mcp")
	e.want401(t, "other resource", "Bearer "+tok)
}

func TestMCPOriginRefused(t *testing.T) {
	e := newVerifyEnv(t)
	_, tok := e.token(t, 123, e.cfg.ResourceURL())
	if rec := e.call("Bearer "+tok, map[string]string{"Origin": "https://evil.example"}); rec.Code != 403 {
		t.Errorf("valid token with Origin = %d, want 403", rec.Code)
	}
	if rec := e.call("", map[string]string{"Origin": "https://evil.example"}); rec.Code != 403 {
		t.Errorf("no token with Origin = %d, want 403", rec.Code)
	}
}
