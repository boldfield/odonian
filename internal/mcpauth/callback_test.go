package mcpauth

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/boldfield/odonian/internal/store"
)

const fakeGHToken = "gho_faketoken123"

type cbEnv struct {
	t       *testing.T
	a       *authorizer
	cb      *callback
	h       http.Handler
	st      store.Store
	cfg     *Config
	gh      *httptest.Server
	tokBody string // JSON body of the fake token endpoint
	tokCode int
	user    string        // JSON body of the fake /user endpoint
	delay   time.Duration // applied to /user only
	tokHits int
	tokForm url.Values
}

func newCBEnv(t *testing.T) *cbEnv {
	t.Helper()
	a, _, cfg := authzSetup(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "cb.db"), []string{"sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &cbEnv{t: t, a: a, st: st, cfg: cfg, tokCode: 200,
		tokBody: `{"access_token":"` + fakeGHToken + `","token_type":"bearer","scope":""}`,
		user:    `{"id":123,"login":"me"}`}
	e.gh = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			e.tokHits++
			_ = r.ParseForm()
			e.tokForm = r.PostForm
			if r.Header.Get("Accept") != "application/json" {
				t.Errorf("token Accept %q", r.Header.Get("Accept"))
			}
			w.WriteHeader(e.tokCode)
			_, _ = w.Write([]byte(e.tokBody))
		case "/user":
			time.Sleep(e.delay)
			if r.Header.Get("Authorization") != "Bearer "+fakeGHToken {
				w.WriteHeader(401)
				return
			}
			_, _ = w.Write([]byte(e.user))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(e.gh.Close)
	e.cb = newCallback(a, st)
	e.cb.githubTokenURL = e.gh.URL + "/token"
	e.cb.githubAPIURL = e.gh.URL
	mux := http.NewServeMux()
	a.register(mux)
	e.cb.register(mux)
	e.h = mux
	return e
}

// start runs authorize + approve and returns the session id and upstream state.
func (e *cbEnv) start(approve bool) (sid, state string) {
	e.t.Helper()
	rec := getAuthz(e.h, validQuery(e.cfg))
	sid = sessionFrom(e.t, rec)
	p, _ := e.a.pending.Get(sid)
	if approve {
		rec := postAuthz(e.h, sid, url.Values{"csrf_token": {p.CSRFToken}, "action": {"approve"}})
		if rec.Code != 303 {
			e.t.Fatalf("approve: %d", rec.Code)
		}
		p, _ = e.a.pending.Get(sid)
	}
	return sid, p.UpstreamState
}

func (e *cbEnv) call(sid string, q url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/oauth/github/callback?"+q.Encode(), nil)
	if sid != "" {
		req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: sid})
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func TestCallbackSuccess(t *testing.T) {
	e := newCBEnv(t)
	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(orig)
	sid, state := e.start(true)
	rec := e.call(sid, url.Values{"state": {state}, "code": {"ghcode"}})
	if rec.Code != 303 {
		t.Fatalf("code %d: %s", rec.Code, rec.Body)
	}
	loc, _ := url.Parse(rec.Header().Get("Location"))
	q := loc.Query()
	if loc.Host != "a.example" || q.Get("state") != "st1" || q.Get("iss") != e.cfg.Issuer() || q.Get("code") == "" {
		t.Fatalf("location %s", loc)
	}
	info, err := e.st.LookupMCPAuthCode(context.Background(), q.Get("code"))
	if err != nil || info.GitHubUserID != 123 || info.GitHubLogin != "me" || info.ClientID != "a" ||
		info.RedirectURI != "https://a.example/cb" || info.CodeChallenge != "chal" || info.Resource != e.cfg.ResourceURL() {
		t.Fatalf("info %+v err %v", info, err)
	}
	if e.tokForm.Get("client_id") != "cid" || e.tokForm.Get("client_secret") != "secret" || e.tokForm.Get("code") != "ghcode" ||
		e.tokForm.Get("redirect_uri") != e.cfg.Issuer()+"/oauth/github/callback" || e.tokForm.Get("code_verifier") == "" {
		t.Errorf("token form %v", e.tokForm)
	}
	cleared := false
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookieName && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Error("session cookie not cleared")
	}
	out := buf.String()
	if !strings.Contains(out, "123") || !strings.Contains(out, "me") {
		t.Errorf("log lacks sign-in record: %q", out)
	}
	for _, secret := range []string{fakeGHToken, q.Get("code"), "secret", sid, e.tokForm.Get("code_verifier")} {
		if strings.Contains(out, secret) {
			t.Errorf("log contains secret %q", secret)
		}
	}
	// Cannot be completed twice.
	if rec := e.call(sid, url.Values{"state": {state}, "code": {"ghcode"}}); rec.Code != 400 {
		t.Errorf("second completion: %d", rec.Code)
	}
}

func TestCallbackRefusals(t *testing.T) {
	cases := []struct {
		name string
		mod  func(e *cbEnv)
		want int
	}{
		{"not allowlisted", func(e *cbEnv) { e.user = `{"id":999,"login":"me"}` }, 403},
		{"scope granted", func(e *cbEnv) { e.tokBody = `{"access_token":"` + fakeGHToken + `","scope":"repo"}` }, 403},
		{"token endpoint failure", func(e *cbEnv) { e.tokCode = 500 }, 502},
		{"token endpoint error body", func(e *cbEnv) { e.tokBody = `{"error":"bad_verification_code"}` }, 502},
		{"user malformed", func(e *cbEnv) { e.user = `{}` }, 502},
		{"api timeout", func(e *cbEnv) { e.cb.timeout = 50 * time.Millisecond; e.delay = 300 * time.Millisecond }, 502},
	}
	for _, c := range cases {
		e := newCBEnv(t)
		c.mod(e)
		sid, state := e.start(true)
		rec := e.call(sid, url.Values{"state": {state}, "code": {"ghcode"}})
		if rec.Code != c.want || rec.Header().Get("Location") != "" {
			t.Errorf("%s: code %d location %q", c.name, rec.Code, rec.Header().Get("Location"))
		}
		if c.name == "api timeout" && e.tokHits != 1 {
			t.Errorf("api timeout: token exchange hits %d, want 1", e.tokHits)
		}
	}
}

func TestCallbackRepeatedParams(t *testing.T) {
	e := newCBEnv(t)
	sid, state := e.start(true)
	for _, q := range []url.Values{
		{"state": {state}, "error": {"x", "y"}},
		{"state": {state}, "code": {"ghcode"}, "foo": {"1", "2"}},
	} {
		if rec := e.call(sid, q); rec.Code != 400 || rec.Header().Get("Location") != "" {
			t.Errorf("%v: code %d", q, rec.Code)
		}
	}
	if rec := e.call(sid, url.Values{"state": {state}, "code": {"ghcode"}}); rec.Code != 303 {
		t.Errorf("rightful request after refusals: %d", rec.Code)
	}
}

func TestCallbackGitHubError(t *testing.T) {
	e := newCBEnv(t)
	sid, state := e.start(true)
	rec := e.call(sid, url.Values{"state": {state}, "error": {"access_denied"}})
	loc, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != 303 || loc.Query().Get("error") != "access_denied" || loc.Query().Get("state") != "st1" || loc.Query().Get("iss") == "" {
		t.Fatalf("code %d location %v", rec.Code, loc)
	}
}

func TestCallbackCookieChecks(t *testing.T) {
	e := newCBEnv(t)
	sid, state := e.start(true)
	otherSid, _ := e.start(true)

	q := url.Values{"state": {state}, "code": {"ghcode"}}
	if rec := e.call("", q); rec.Code != 400 {
		t.Errorf("no cookie: %d", rec.Code)
	}
	if rec := e.call(otherSid, q); rec.Code != 400 {
		t.Errorf("foreign cookie: %d", rec.Code)
	}
	if rec := e.call(sid, url.Values{"code": {"ghcode"}}); rec.Code != 400 {
		t.Errorf("no state: %d", rec.Code)
	}
	if rec := e.call(sid, url.Values{"state": {"unknown"}, "code": {"ghcode"}}); rec.Code != 400 {
		t.Errorf("unknown state: %d", rec.Code)
	}
	// The rightful browser can still complete its own request.
	if rec := e.call(sid, q); rec.Code != 303 {
		t.Errorf("rightful browser: %d", rec.Code)
	}
}

func TestCallbackNotApproved(t *testing.T) {
	e := newCBEnv(t)
	sid, _ := e.start(false)
	for _, st := range []string{"", "guess"} {
		q := url.Values{"code": {"ghcode"}}
		if st != "" {
			q.Set("state", st)
		}
		if rec := e.call(sid, q); rec.Code != 400 {
			t.Errorf("state %q: %d", st, rec.Code)
		}
	}
	if _, ok := e.a.pending.Get(sid); !ok {
		t.Error("unapproved request was consumed")
	}
}

func TestNewMuxServesCallback(t *testing.T) {
	_, _, cfg := authzSetup(t)
	h := Wrap(cfg, NewMux(cfg, nil, nil))
	req := httptest.NewRequest("GET", "https://odonian-mcp.example.ts.net/oauth/github/callback", nil)
	req.Host = cfg.Host()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Errorf("code %d", rec.Code)
	}
}
