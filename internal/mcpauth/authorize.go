package mcpauth

import (
	"crypto/sha256"
	"encoding/base64"
	"html/template"
	"net/http"
	"net/url"
	"sync"
)

// defaultGitHubAuthorizeURL is the GitHub OAuth authorize endpoint.
const defaultGitHubAuthorizeURL = "https://github.com/login/oauth/authorize"

// pageCSP must not include form-action. Browsers apply it to every redirect
// that follows a form submission, and the Approve/Cancel redirect chain leaves
// this origin (GitHub, then the client's redirect URI on any loopback port or
// claude.ai), so an allowlist would block sign-in.
const pageCSP = "frame-ancestors 'none'; default-src 'none'; style-src 'unsafe-inline'"

var consentTmpl = template.Must(template.New("consent").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Authorize access</title>
<style>body{font-family:sans-serif;max-width:32em;margin:3em auto;padding:0 1em}button{font-size:1em;padding:.5em 1em;margin-right:.5em}</style>
</head><body>
<h1>Authorize access</h1>
<p><strong>{{.ClientName}}</strong> wants operator access to Odonian. After you approve, you will sign in with GitHub and be sent back to <strong>{{.RedirectHost}}</strong>.</p>
<form method="post" action="/oauth/authorize">
<input type="hidden" name="csrf_token" value="{{.CSRF}}">
<button type="submit" name="action" value="approve">Approve</button>
<button type="submit" name="action" value="cancel">Cancel</button>
</form>
</body></html>
`))

var errorTmpl = template.Must(template.New("error").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Authorization error</title>
<style>body{font-family:sans-serif;max-width:32em;margin:3em auto;padding:0 1em}</style>
</head><body>
<h1>Authorization error</h1>
<p>{{.Message}}</p>
</body></html>
`))

// authorizer serves /oauth/authorize.
type authorizer struct {
	cfg      *Config
	registry *Registry
	pending  *PendingStore

	// githubAuthorizeURL is the base of the redirect to GitHub; tests point it at a fake.
	githubAuthorizeURL string

	// approveMu makes the consent check and MarkConsented one step.
	approveMu sync.Mutex
}

func newAuthorizer(cfg *Config) *authorizer {
	return &authorizer{
		cfg:                cfg,
		registry:           NewRegistry(cfg.Clients),
		pending:            NewPendingStore(nil),
		githubAuthorizeURL: defaultGitHubAuthorizeURL,
	}
}

func (a *authorizer) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /oauth/authorize", a.handleGet)
	mux.HandleFunc("POST /oauth/authorize", a.handlePost)
}

func setPageHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", pageCSP)
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Type", "text/html; charset=utf-8")
}

func (a *authorizer) errorPage(w http.ResponseWriter, status int, msg string) {
	setPageHeaders(w)
	w.WriteHeader(status)
	_ = errorTmpl.Execute(w, struct{ Message string }{msg})
}

// redirectToClient redirects to a registry-validated redirect URI with the given
// query parameters and iss.
func (a *authorizer) redirectToClient(w http.ResponseWriter, r *http.Request, redirectURI string, params url.Values) {
	u, err := url.Parse(redirectURI)
	if err != nil {
		a.errorPage(w, http.StatusBadRequest, "The redirect URI is invalid.")
		return
	}
	q := u.Query()
	for k, vs := range params {
		for _, v := range vs {
			q.Add(k, v)
		}
	}
	q.Set("iss", a.cfg.Issuer())
	u.RawQuery = q.Encode()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

func oauthError(code, state string) url.Values {
	v := url.Values{"error": {code}}
	if state != "" {
		v.Set("state", state)
	}
	return v
}

func (a *authorizer) handleGet(w http.ResponseWriter, r *http.Request) {
	get := func(name string) (string, error) { return Param(r, name) }

	clientID, err := get("client_id")
	if err != nil || clientID == "" {
		a.errorPage(w, http.StatusBadRequest, "The client_id is missing or invalid.")
		return
	}
	client, ok := a.registry.Lookup(clientID)
	if !ok {
		a.errorPage(w, http.StatusBadRequest, "The client_id is not recognised.")
		return
	}
	redirectURI, err := get("redirect_uri")
	if err != nil || redirectURI == "" || !client.RedirectAllowed(redirectURI) {
		a.errorPage(w, http.StatusBadRequest, "The redirect_uri is not allowed for this client.")
		return
	}

	// From here the redirect URI is validated; errors go back to the client.
	state, stateErr := get("state")
	if stateErr != nil {
		state = ""
	}
	fail := func(code string) { a.redirectToClient(w, r, redirectURI, oauthError(code, state)) }
	if stateErr != nil {
		fail("invalid_request")
		return
	}

	for _, vals := range r.Form {
		if len(vals) > 1 {
			fail("invalid_request")
			return
		}
	}

	responseType, rtErr := get("response_type")
	challenge, chErr := get("code_challenge")
	method, mErr := get("code_challenge_method")
	resource, resErr := get("resource")
	if rtErr != nil || chErr != nil || mErr != nil || resErr != nil ||
		responseType == "" || challenge == "" || method == "" || resource == "" {
		fail("invalid_request")
		return
	}
	if responseType != "code" {
		fail("unsupported_response_type")
		return
	}
	if method != "S256" {
		fail("invalid_request")
		return
	}
	if resource != a.cfg.ResourceURL() {
		fail("invalid_target")
		return
	}

	sid, err := a.pending.Create(PendingParams{
		ClientID:      clientID,
		RedirectURI:   redirectURI,
		ClientState:   state,
		CodeChallenge: challenge,
		Resource:      resource,
	})
	if err == ErrPendingFull {
		a.errorPage(w, http.StatusServiceUnavailable, "Too many sign-ins are in progress. Try again in a few minutes.")
		return
	}
	if err != nil {
		a.errorPage(w, http.StatusInternalServerError, "Internal error.")
		return
	}
	p, ok := a.pending.Get(sid)
	if !ok {
		a.errorPage(w, http.StatusInternalServerError, "Internal error.")
		return
	}

	name := client.Name
	if name == "" {
		name = client.ClientID
	}
	redirectHost := redirectURI
	if u, err := url.Parse(redirectURI); err == nil && u.Host != "" {
		redirectHost = u.Host
	}
	SetSessionCookie(w, sid)
	setPageHeaders(w)
	_ = consentTmpl.Execute(w, struct{ ClientName, RedirectHost, CSRF string }{name, redirectHost, p.CSRFToken})
}

func (a *authorizer) handlePost(w http.ResponseWriter, r *http.Request) {
	forbidden := func() {
		a.errorPage(w, http.StatusForbidden, "This request could not be verified. Start again from your client.")
	}
	sid, ok := SessionIDFromRequest(r)
	if !ok {
		forbidden()
		return
	}
	if err := r.ParseForm(); err != nil {
		a.errorPage(w, http.StatusBadRequest, "Malformed request.")
		return
	}
	p, ok := a.pending.Get(sid)
	if !ok || len(r.PostForm["csrf_token"]) != 1 || !CSRFTokenValid(p, r.PostForm.Get("csrf_token")) {
		forbidden()
		return
	}
	if len(r.PostForm["action"]) != 1 {
		a.errorPage(w, http.StatusBadRequest, "Malformed request.")
		return
	}

	switch r.PostForm.Get("action") {
	case "cancel":
		a.pending.Delete(sid)
		ClearSessionCookie(w)
		a.redirectToClient(w, r, p.RedirectURI, oauthError("access_denied", p.ClientState))
	case "approve":
		a.approveMu.Lock()
		cur, ok := a.pending.Get(sid)
		if !ok || cur.Consented {
			a.approveMu.Unlock()
			a.errorPage(w, http.StatusConflict, "This request was already approved or has expired.")
			return
		}
		cur, err := a.pending.MarkConsented(sid)
		a.approveMu.Unlock()
		if err != nil {
			a.errorPage(w, http.StatusConflict, "This request has expired.")
			return
		}
		sum := sha256.Sum256([]byte(cur.UpstreamVerifier))
		u, err := url.Parse(a.githubAuthorizeURL)
		if err != nil {
			a.errorPage(w, http.StatusInternalServerError, "Internal error.")
			return
		}
		q := url.Values{
			"client_id":             {a.cfg.GitHubClientID},
			"redirect_uri":          {a.cfg.Issuer() + "/oauth/github/callback"},
			"scope":                 {""},
			"state":                 {cur.UpstreamState},
			"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
			"code_challenge_method": {"S256"},
		}
		u.RawQuery = q.Encode()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		http.Redirect(w, r, u.String(), http.StatusSeeOther)
	default:
		a.errorPage(w, http.StatusBadRequest, "Unknown action.")
	}
}
