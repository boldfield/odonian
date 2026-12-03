package mcpauth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/boldfield/odonian/internal/store"
)

const e2eVerifier = "e2e-verifier-0123456789-0123456789-0123456789"

// e2eEnv is the real listener handler over a real store, with a fake GitHub.
type e2eEnv struct {
	t   *testing.T
	cfg *Config
	st  store.Store
	h   http.Handler
	gh  *httptest.Server
}

// handlerTransport serves requests for the public host from h and sends everything else
// (the fake GitHub) over the network.
type handlerTransport struct {
	host string
	h    http.Handler
}

func (ht handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != ht.host {
		return http.DefaultTransport.RoundTrip(req)
	}
	sreq := req.Clone(req.Context())
	sreq.Host = req.URL.Host
	sreq.RequestURI = req.URL.RequestURI()
	sreq.RemoteAddr = "192.0.2.1:1234"
	rec := httptest.NewRecorder()
	ht.h.ServeHTTP(rec, sreq)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

func newE2EEnv(t *testing.T) *e2eEnv {
	t.Helper()
	cfg, err := LoadConfig(envFrom(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "e2e.db"), []string{"sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &e2eEnv{t: t, cfg: cfg, st: st}
	e.gh = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/authorize":
			// The user signs in at GitHub and is sent back with a code and the state they were given.
			q := r.URL.Query()
			back := q.Get("redirect_uri") + "?" + url.Values{"code": {"ghcode"}, "state": {q.Get("state")}}.Encode()
			http.Redirect(w, r, back, http.StatusFound)
		case "/token":
			_, _ = w.Write([]byte(`{"access_token":"gho_fake","token_type":"bearer","scope":""}`))
		case "/user":
			_, _ = w.Write([]byte(`{"id":123,"login":"octo"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(e.gh.Close)
	e.h = NewServer(cfg, st, nil, WithGitHubURLs(e.gh.URL+"/authorize", e.gh.URL+"/token", e.gh.URL)).Handler
	return e
}

// browser returns a client with its own cookie jar that never follows redirects.
func (e *e2eEnv) browser() *http.Client {
	jar, err := cookiejar.New(nil)
	if err != nil {
		e.t.Fatal(err)
	}
	return &http.Client{
		Jar:           jar,
		Transport:     handlerTransport{host: e.cfg.Host(), h: e.h},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (e *e2eEnv) do(c *http.Client, req *http.Request) (*http.Response, string) {
	e.t.Helper()
	resp, err := c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (e *e2eEnv) get(c *http.Client, u string) (*http.Response, string) {
	e.t.Helper()
	req, _ := http.NewRequest("GET", u, nil)
	return e.do(c, req)
}

func (e *e2eEnv) postForm(c *http.Client, u string, form url.Values) (*http.Response, string) {
	e.t.Helper()
	req, _ := http.NewRequest("POST", u, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return e.do(c, req)
}

func (e *e2eEnv) wantStatus(resp *http.Response, body string, want int) {
	e.t.Helper()
	if resp.StatusCode != want {
		e.t.Fatalf("%s %s: status %d, want %d: %s", resp.Request.Method, resp.Request.URL, resp.StatusCode, want, body)
	}
}

func (e *e2eEnv) location(resp *http.Response) *url.URL {
	e.t.Helper()
	loc, err := resp.Location()
	if err != nil {
		e.t.Fatalf("no redirect from %s (%d): %v", resp.Request.URL, resp.StatusCode, err)
	}
	return loc
}

var csrfRE = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

// authorizeAndApprove runs GET /oauth/authorize and the consent POST in c and returns the
// redirect to GitHub.
func (e *e2eEnv) authorizeAndApprove(c *http.Client, authzEndpoint string) *url.URL {
	e.t.Helper()
	sum := sha256.Sum256([]byte(e2eVerifier))
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {"a"},
		"redirect_uri":          {"https://a.example/cb"},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
		"resource":              {e.cfg.ResourceURL()},
		"state":                 {"client-state"},
	}
	resp, body := e.get(c, authzEndpoint+"?"+q.Encode())
	e.wantStatus(resp, body, 200)
	m := csrfRE.FindStringSubmatch(body)
	if m == nil {
		e.t.Fatalf("no csrf token on consent page: %s", body)
	}
	resp, body = e.postForm(c, authzEndpoint, url.Values{"csrf_token": {m[1]}, "action": {"approve"}})
	e.wantStatus(resp, body, 303)
	gh := e.location(resp)
	if !strings.HasPrefix(gh.String(), e.gh.URL+"/authorize") {
		e.t.Fatalf("redirect to %s, want the fake GitHub", gh)
	}
	return gh
}

// signIn runs the whole browser leg and returns the authorization code.
func (e *e2eEnv) signIn(authzEndpoint string) string {
	e.t.Helper()
	c := e.browser()
	gh := e.authorizeAndApprove(c, authzEndpoint)
	resp, body := e.get(c, gh.String())
	e.wantStatus(resp, body, 302)
	resp, body = e.get(c, e.location(resp).String())
	e.wantStatus(resp, body, 303)
	final := e.location(resp)
	q := final.Query()
	if final.Host != "a.example" || q.Get("state") != "client-state" || q.Get("iss") != e.cfg.Issuer() || q.Get("code") == "" {
		e.t.Fatalf("final redirect %s", final)
	}
	return q.Get("code")
}

type e2eTokens struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Error   string `json:"error"`
}

func (e *e2eEnv) token(tokenEndpoint string, form url.Values) (int, e2eTokens) {
	e.t.Helper()
	resp, body := e.postForm(e.browser(), tokenEndpoint, form)
	var tk e2eTokens
	if err := json.Unmarshal([]byte(body), &tk); err != nil {
		e.t.Fatalf("token response %q: %v", body, err)
	}
	return resp.StatusCode, tk
}

func (e *e2eEnv) whoami(mcpURL, access string) (*http.Response, string) {
	e.t.Helper()
	req, _ := http.NewRequest("POST", mcpURL, strings.NewReader(whoamiCall))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if access != "" {
		req.Header.Set("Authorization", "Bearer "+access)
	}
	return e.do(e.browser(), req)
}

func (e *e2eEnv) wantWhoami(mcpURL, access string) {
	e.t.Helper()
	resp, body := e.whoami(mcpURL, access)
	e.wantStatus(resp, body, 200)
	if !strings.Contains(body, `"login":"octo"`) || !strings.Contains(body, `"id":123`) {
		e.t.Fatalf("whoami body %s", body)
	}
}

func (e *e2eEnv) wantRefused(mcpURL, access string) {
	e.t.Helper()
	resp, body := e.whoami(mcpURL, access)
	e.wantStatus(resp, body, 401)
	if resp.Header.Get("WWW-Authenticate") == "" {
		e.t.Fatal("401 without WWW-Authenticate")
	}
}

func TestEndToEndSignIn(t *testing.T) {
	e := newE2EEnv(t)
	c := e.browser()
	base := e.cfg.Issuer()

	// Discovery: use the endpoints the metadata documents name.
	var prm struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
	}
	resp, body := e.get(c, base+"/.well-known/oauth-protected-resource/mcp")
	e.wantStatus(resp, body, 200)
	if err := json.Unmarshal([]byte(body), &prm); err != nil || len(prm.AuthorizationServers) != 1 {
		t.Fatalf("resource metadata %s: %v", body, err)
	}
	var asm struct {
		Issuer        string `json:"issuer"`
		AuthzEndpoint string `json:"authorization_endpoint"`
		TokenEndpoint string `json:"token_endpoint"`
	}
	resp, body = e.get(c, prm.AuthorizationServers[0]+"/.well-known/oauth-authorization-server")
	e.wantStatus(resp, body, 200)
	if err := json.Unmarshal([]byte(body), &asm); err != nil || asm.AuthzEndpoint == "" || asm.TokenEndpoint == "" {
		t.Fatalf("authorization server metadata %s: %v", body, err)
	}
	mcpURL := prm.Resource

	// No token: 401 pointing at the resource metadata.
	resp, body = e.whoami(mcpURL, "")
	e.wantStatus(resp, body, 401)
	if got, want := resp.Header.Get("WWW-Authenticate"), `Bearer resource_metadata="`+base+`/.well-known/oauth-protected-resource/mcp"`; got != want {
		t.Fatalf("WWW-Authenticate = %q, want %q", got, want)
	}

	code := e.signIn(asm.AuthzEndpoint)
	status, tk := e.token(asm.TokenEndpoint, url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "client_id": {"a"},
		"code_verifier": {e2eVerifier}, "resource": {mcpURL},
	})
	if status != 200 || tk.Access == "" || tk.Refresh == "" {
		t.Fatalf("code exchange: %d %+v", status, tk)
	}
	e.wantWhoami(mcpURL, tk.Access)

	refresh := func(rt string) (int, e2eTokens) {
		return e.token(asm.TokenEndpoint, url.Values{
			"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {"a"}, "resource": {mcpURL},
		})
	}
	status, tk2 := refresh(tk.Refresh)
	if status != 200 || tk2.Access == "" || tk2.Refresh == "" || tk2.Refresh == tk.Refresh {
		t.Fatalf("refresh: %d %+v", status, tk2)
	}
	e.wantWhoami(mcpURL, tk2.Access)

	// Reusing the first refresh token is a replay: invalid_grant, and the grant is revoked.
	status, bad := refresh(tk.Refresh)
	if status != 400 || bad.Error != "invalid_grant" {
		t.Fatalf("refresh replay: %d %+v", status, bad)
	}
	e.wantRefused(mcpURL, tk2.Access)

	// Sign in again; once the user leaves the allowlist the token stops working.
	code = e.signIn(asm.AuthzEndpoint)
	status, tk3 := e.token(asm.TokenEndpoint, url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "client_id": {"a"},
		"code_verifier": {e2eVerifier}, "resource": {mcpURL},
	})
	if status != 200 {
		t.Fatalf("second code exchange: %d %+v", status, tk3)
	}
	e.wantWhoami(mcpURL, tk3.Access)
	e.cfg.GitHubUserIDs = []int64{456}
	e.wantRefused(mcpURL, tk3.Access)
}

func TestEndToEndCallbackRefusesOtherBrowser(t *testing.T) {
	e := newE2EEnv(t)
	a, b := e.browser(), e.browser()
	gh := e.authorizeAndApprove(a, e.cfg.Issuer()+"/oauth/authorize")
	state := gh.Query().Get("state")
	if state == "" {
		t.Fatal("no upstream state")
	}

	// Browser B is sent to the callback with A's state, but holds no matching session cookie.
	cb := e.cfg.Issuer() + "/oauth/github/callback?" + url.Values{"code": {"ghcode"}, "state": {state}}.Encode()
	resp, body := e.get(b, cb)
	e.wantStatus(resp, body, 400)
	if resp.Header.Get("Location") != "" {
		t.Fatalf("B was redirected to %s", resp.Header.Get("Location"))
	}

	// B's attempt did not burn A's request, and no code was issued to anyone.
	var n int
	if err := e.st.(interface{ Conn() *sql.DB }).Conn().QueryRow(`SELECT COUNT(*) FROM mcp_auth_code`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d auth codes issued", n)
	}
}

func TestRevokeUnconfiguredAtStartup(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "m.db"), []string{"sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := testConfig(t) // users 123 and 456, client "a"
	ctx := context.Background()
	kept, err := st.CreateMCPGrant(ctx, 123, "kept", "a", cfg.ResourceURL())
	if err != nil {
		t.Fatal(err)
	}
	gone, err := st.CreateMCPGrant(ctx, 999, "gone", "a", cfg.ResourceURL())
	if err != nil {
		t.Fatal(err)
	}
	goneClient, err := st.CreateMCPGrant(ctx, 123, "kept", "removed-client", cfg.ResourceURL())
	if err != nil {
		t.Fatal(err)
	}
	keptTok, _, _ := st.IssueMCPAccessToken(ctx, kept.ID)
	goneTok, _, _ := st.IssueMCPAccessToken(ctx, gone.ID)

	StartMaintenance(ctx, cfg, st, time.Hour)

	if _, err := st.LookupMCPAccessToken(ctx, keptTok); err != nil {
		t.Errorf("configured grant was revoked: %v", err)
	}
	if _, err := st.LookupMCPAccessToken(ctx, goneTok); err == nil {
		t.Error("grant for an unconfigured user survived startup")
	}
	revoked := map[string]bool{}
	grants, err := st.ListMCPGrants(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range grants {
		revoked[g.ID] = g.RevokedAt != nil
	}
	if revoked[kept.ID] || !revoked[gone.ID] || !revoked[goneClient.ID] {
		t.Errorf("revoked = %v", revoked)
	}
}
