package mcpauth

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func authzSetup(t *testing.T) (*authorizer, http.Handler, *Config) {
	t.Helper()
	e := validEnv()
	e[EnvClients] = `[{"client_id":"a","name":"<script>alert(1)</script>","redirect_uris":["https://a.example/cb"]}]`
	cfg, err := LoadConfig(envFrom(e))
	if err != nil {
		t.Fatal(err)
	}
	a := newAuthorizer(cfg)
	mux := http.NewServeMux()
	a.register(mux)
	return a, mux, cfg
}

func validQuery(cfg *Config) url.Values {
	return url.Values{
		"response_type":         {"code"},
		"client_id":             {"a"},
		"redirect_uri":          {"https://a.example/cb"},
		"code_challenge":        {"chal"},
		"code_challenge_method": {"S256"},
		"resource":              {cfg.ResourceURL()},
		"state":                 {"st1"},
	}
}

func getAuthz(h http.Handler, q url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/oauth/authorize?"+q.Encode(), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func postAuthz(h http.Handler, sid string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/oauth/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if sid != "" {
		req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: sid})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func sessionFrom(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookieName {
			return c.Value
		}
	}
	t.Fatal("no session cookie")
	return ""
}

func TestAuthorizeGetPageErrors(t *testing.T) {
	_, h, cfg := authzSetup(t)
	cases := map[string]func(q url.Values){
		"unknown client":    func(q url.Values) { q.Set("client_id", "nope") },
		"missing client":    func(q url.Values) { q.Del("client_id") },
		"repeated client":   func(q url.Values) { q.Add("client_id", "a") },
		"redirect mismatch": func(q url.Values) { q.Set("redirect_uri", "https://evil.example/cb") },
		"missing redirect":  func(q url.Values) { q.Del("redirect_uri") },
		"repeated redirect": func(q url.Values) { q.Add("redirect_uri", "https://a.example/cb") },
	}
	for name, mod := range cases {
		q := validQuery(cfg)
		mod(q)
		rec := getAuthz(h, q)
		if rec.Code != 400 || rec.Header().Get("Location") != "" {
			t.Errorf("%s: code %d location %q", name, rec.Code, rec.Header().Get("Location"))
		}
		if rec.Header().Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s: missing page headers", name)
		}
	}
}

func TestAuthorizeGetRedirectErrors(t *testing.T) {
	_, h, cfg := authzSetup(t)
	cases := map[string]struct {
		mod  func(q url.Values)
		code string
	}{
		"wrong response_type":   {func(q url.Values) { q.Set("response_type", "token") }, "unsupported_response_type"},
		"missing response_type": {func(q url.Values) { q.Del("response_type") }, "invalid_request"},
		"missing challenge":     {func(q url.Values) { q.Del("code_challenge") }, "invalid_request"},
		"plain method":          {func(q url.Values) { q.Set("code_challenge_method", "plain") }, "invalid_request"},
		"missing method":        {func(q url.Values) { q.Del("code_challenge_method") }, "invalid_request"},
		"missing resource":      {func(q url.Values) { q.Del("resource") }, "invalid_request"},
		"wrong resource":        {func(q url.Values) { q.Set("resource", cfg.ResourceURL()+"/") }, "invalid_target"},
		"repeated challenge":    {func(q url.Values) { q.Add("code_challenge", "x") }, "invalid_request"},
		"repeated resource":     {func(q url.Values) { q.Add("resource", cfg.ResourceURL()) }, "invalid_request"},
		"repeated scope":        {func(q url.Values) { q.Add("scope", "operator"); q.Add("scope", "other") }, "invalid_request"},
		"repeated unknown":      {func(q url.Values) { q.Add("extra", "1"); q.Add("extra", "2") }, "invalid_request"},
	}
	for name, c := range cases {
		q := validQuery(cfg)
		c.mod(q)
		rec := getAuthz(h, q)
		if rec.Code != http.StatusSeeOther {
			t.Errorf("%s: code %d", name, rec.Code)
			continue
		}
		loc, _ := url.Parse(rec.Header().Get("Location"))
		if loc.Host != "a.example" || loc.Path != "/cb" {
			t.Errorf("%s: redirected to %s", name, loc)
		}
		lq := loc.Query()
		if lq.Get("error") != c.code || lq.Get("state") != "st1" || lq.Get("iss") != cfg.Issuer() {
			t.Errorf("%s: query %v", name, lq)
		}
	}
	// Repeated state: redirect without a state.
	q := validQuery(cfg)
	q.Add("state", "st2")
	rec := getAuthz(h, q)
	loc, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != 303 || loc.Query().Get("error") != "invalid_request" || loc.Query().Has("state") {
		t.Errorf("repeated state: %d %v", rec.Code, loc)
	}
}

func TestAuthorizeGetConsentPage(t *testing.T) {
	a, h, cfg := authzSetup(t)
	rec := getAuthz(h, validQuery(cfg))
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	var c *http.Cookie
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == SessionCookieName {
			c = ck
		}
	}
	if c == nil || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.MaxAge != 600 || c.Domain != "" {
		t.Fatalf("cookie %+v", c)
	}
	p, ok := a.pending.Get(c.Value)
	if !ok || p.Consented {
		t.Fatal("pending request missing or consented")
	}
	body := rec.Body.String()
	if strings.Contains(body, "<script>") || !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Errorf("client name not escaped: %s", body)
	}
	if !strings.Contains(body, "a.example") || !strings.Contains(body, p.CSRFToken) ||
		!strings.Contains(body, `action="/oauth/authorize"`) || !strings.Contains(body, `value="cancel"`) || !strings.Contains(body, `value="approve"`) {
		t.Errorf("page: %s", body)
	}
	want := map[string]string{
		"Content-Security-Policy": "frame-ancestors 'none'; default-src 'none'; style-src 'unsafe-inline'",
		"X-Frame-Options":         "DENY",
		"Cache-Control":           "no-store",
		"Referrer-Policy":         "no-referrer",
	}
	for k, v := range want {
		if rec.Header().Get(k) != v {
			t.Errorf("%s = %q", k, rec.Header().Get(k))
		}
	}
}

func TestAuthorizePendingFull(t *testing.T) {
	a, h, cfg := authzSetup(t)
	for i := 0; i < maxPending; i++ {
		if _, err := a.pending.Create(PendingParams{ClientID: "a"}); err != nil {
			t.Fatal(err)
		}
	}
	if rec := getAuthz(h, validQuery(cfg)); rec.Code != 503 {
		t.Errorf("code %d", rec.Code)
	}
}

func TestAuthorizePostForbidden(t *testing.T) {
	a, h, cfg := authzSetup(t)
	rec1 := getAuthz(h, validQuery(cfg))
	sid1 := sessionFrom(t, rec1)
	p1, _ := a.pending.Get(sid1)
	rec2 := getAuthz(h, validQuery(cfg))
	sid2 := sessionFrom(t, rec2)

	cases := map[string]*httptest.ResponseRecorder{
		"no cookie":      postAuthz(h, "", url.Values{"action": {"approve"}, "csrf_token": {p1.CSRFToken}}),
		"foreign cookie": postAuthz(h, sid2, url.Values{"action": {"approve"}, "csrf_token": {p1.CSRFToken}}),
		"wrong csrf":     postAuthz(h, sid1, url.Values{"action": {"approve"}, "csrf_token": {"wrong"}}),
		"no csrf":        postAuthz(h, sid1, url.Values{"action": {"approve"}}),
		"unknown cookie": postAuthz(h, "bogus", url.Values{"action": {"approve"}, "csrf_token": {p1.CSRFToken}}),
		"cancel no csrf": postAuthz(h, sid1, url.Values{"action": {"cancel"}}),
	}
	for name, rec := range cases {
		if rec.Code != 403 {
			t.Errorf("%s: code %d", name, rec.Code)
		}
	}
	for _, sid := range []string{sid1, sid2} {
		p, ok := a.pending.Get(sid)
		if !ok || p.Consented {
			t.Errorf("pending %s changed: ok=%v consented=%v", sid, ok, p.Consented)
		}
	}
}

func TestAuthorizeApprove(t *testing.T) {
	a, h, cfg := authzSetup(t)
	a.githubAuthorizeURL = "https://github.test/authorize"
	sid := sessionFrom(t, getAuthz(h, validQuery(cfg)))
	p, _ := a.pending.Get(sid)
	form := url.Values{"action": {"approve"}, "csrf_token": {p.CSRFToken}}
	rec := postAuthz(h, sid, form)
	if rec.Code != 303 {
		t.Fatalf("code %d", rec.Code)
	}
	loc, _ := url.Parse(rec.Header().Get("Location"))
	if loc.Scheme+"://"+loc.Host+loc.Path != "https://github.test/authorize" {
		t.Errorf("location %s", loc)
	}
	q := loc.Query()
	if !q.Has("scope") || q.Get("scope") != "" {
		t.Errorf("scope: %v", q)
	}
	if q.Get("client_id") != "cid" || q.Get("redirect_uri") != cfg.Issuer()+"/oauth/github/callback" || q.Get("code_challenge_method") != "S256" {
		t.Errorf("query %v", q)
	}
	cur, _ := a.pending.Get(sid)
	if !cur.Consented || q.Get("state") == "" || q.Get("state") != cur.UpstreamState {
		t.Errorf("state %q consented %v", q.Get("state"), cur.Consented)
	}
	sum := sha256.Sum256([]byte(cur.UpstreamVerifier))
	if q.Get("code_challenge") != base64.RawURLEncoding.EncodeToString(sum[:]) {
		t.Error("challenge does not match upstream verifier")
	}
	if strings.Contains(loc.String(), "secret") {
		t.Error("client secret leaked")
	}

	// A second approve is refused and does not change the upstream state.
	if rec := postAuthz(h, sid, form); rec.Code != 409 {
		t.Errorf("second approve code %d", rec.Code)
	}
	again, _ := a.pending.Get(sid)
	if again.UpstreamState != cur.UpstreamState {
		t.Error("second approve replaced upstream state")
	}
}

func TestAuthorizeCancel(t *testing.T) {
	a, h, cfg := authzSetup(t)
	sid := sessionFrom(t, getAuthz(h, validQuery(cfg)))
	p, _ := a.pending.Get(sid)
	rec := postAuthz(h, sid, url.Values{"action": {"cancel"}, "csrf_token": {p.CSRFToken}})
	if rec.Code != 303 {
		t.Fatalf("code %d", rec.Code)
	}
	loc, _ := url.Parse(rec.Header().Get("Location"))
	q := loc.Query()
	if loc.Host != "a.example" || q.Get("error") != "access_denied" || q.Get("state") != "st1" || q.Get("iss") != cfg.Issuer() {
		t.Errorf("location %s", loc)
	}
	if _, ok := a.pending.Get(sid); ok {
		t.Error("pending not deleted")
	}
}

func TestNewMuxServesAuthorize(t *testing.T) {
	cfg := testConfig(t)
	h := Wrap(cfg, NewMux(cfg, nil, nil))
	if rec := do(h, "GET", "/oauth/authorize", cfg.Host(), nil); rec.Code != 400 {
		t.Errorf("code %d", rec.Code)
	}
}

func TestNoFormActionDirective(t *testing.T) {
	a, h, cfg := authzSetup(t)
	noFormAction := func(name string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if csp := rec.Header().Get("Content-Security-Policy"); strings.Contains(csp, "form-action") {
			t.Errorf("%s: CSP %q has form-action", name, csp)
		}
	}
	consent := getAuthz(h, validQuery(cfg))
	if consent.Code != 200 {
		t.Errorf("consent code %d", consent.Code)
	}
	noFormAction("consent page", consent)

	q := validQuery(cfg)
	q.Set("client_id", "nope")
	bad := getAuthz(h, q)
	if bad.Code != 400 {
		t.Errorf("unknown client code %d", bad.Code)
	}
	noFormAction("authorize error page", bad)

	cb := newCBEnv(t).call("", url.Values{"state": {"x"}, "code": {"y"}})
	if cb.Code != 400 {
		t.Errorf("callback error code %d", cb.Code)
	}
	if cb.Header().Get("Content-Security-Policy") == "" {
		t.Error("callback error page has no CSP header")
	}
	noFormAction("callback error page", cb)

	sid := sessionFrom(t, consent)
	p, _ := a.pending.Get(sid)
	rec := postAuthz(h, sid, url.Values{"action": {"approve"}, "csrf_token": {p.CSRFToken}})
	if rec.Code != 303 || !strings.HasPrefix(rec.Header().Get("Location"), "https://github.com/login/oauth/authorize?") {
		t.Errorf("approve: code %d location %q", rec.Code, rec.Header().Get("Location"))
	}
	noFormAction("approve redirect", rec)
}
