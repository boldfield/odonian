package mcpauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/boldfield/odonian/internal/store"
)

const (
	defaultGitHubTokenURL = "https://github.com/login/oauth/access_token"
	defaultGitHubAPIURL   = "https://api.github.com"

	githubCallTimeout = 5 * time.Second
	githubMaxBody     = 1 << 20
)

// callback serves GET /oauth/github/callback (docs/features/mcp-server.md, "GitHub callback").
type callback struct {
	*authorizer
	store store.MCPCodeStore

	// githubTokenURL and githubAPIURL are where GitHub is reached; tests point them at a fake.
	githubTokenURL string
	githubAPIURL   string
	timeout        time.Duration
	client         *http.Client
}

func newCallback(a *authorizer, s store.MCPCodeStore) *callback {
	return &callback{
		authorizer:     a,
		store:          s,
		githubTokenURL: defaultGitHubTokenURL,
		githubAPIURL:   defaultGitHubAPIURL,
		timeout:        githubCallTimeout,
		client:         &http.Client{},
	}
}

func (c *callback) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /oauth/github/callback", c.handle)
}

type githubUser struct {
	ID    int64
	Login string
}

func (c *callback) handle(w http.ResponseWriter, r *http.Request) {
	bad := func() {
		c.errorPage(w, http.StatusBadRequest, "This sign-in could not be verified. Start again from your client.")
	}
	if err := r.ParseForm(); err != nil {
		bad()
		return
	}
	for _, vs := range r.Form {
		if len(vs) > 1 {
			bad()
			return
		}
	}
	state := r.Form["state"]
	sid, ok := SessionIDFromRequest(r)
	if len(state) != 1 || !ok {
		bad()
		return
	}
	p, ok := c.pending.TakeForCallback(sid, state[0])
	if !ok {
		bad()
		return
	}
	ClearSessionCookie(w)

	if len(r.Form["error"]) > 0 {
		log.Printf("mcp sign-in declined at GitHub: client=%s", p.ClientID)
		c.redirectToClient(w, r, p.RedirectURI, oauthError("access_denied", p.ClientState))
		return
	}
	codes := r.Form["code"]
	if len(codes) != 1 || codes[0] == "" {
		c.errorPage(w, http.StatusBadRequest, "GitHub did not return a sign-in code.")
		return
	}

	user, err := c.fetchUser(r.Context(), codes[0], p.UpstreamVerifier)
	var refused errRefused
	switch {
	case errors.As(err, &refused):
		log.Printf("mcp sign-in refused: %s client=%s", refused.reason, p.ClientID)
		c.errorPage(w, http.StatusForbidden, "Sign-in was refused: the GitHub authorization carries scopes it should not have.")
		return
	case err != nil:
		log.Printf("mcp sign-in failed talking to GitHub: client=%s: %v", p.ClientID, err)
		c.errorPage(w, http.StatusBadGateway, "GitHub could not be reached or returned an error. Try again.")
		return
	}

	if !c.allowed(user.ID) {
		log.Printf("mcp sign-in refused: user not allowlisted github_id=%d login=%q client=%s", user.ID, user.Login, p.ClientID)
		c.errorPage(w, http.StatusForbidden, "This GitHub account is not allowed to use this server.")
		return
	}

	code, err := c.store.IssueMCPAuthCode(r.Context(), store.MCPAuthCodeParams{
		ClientID:      p.ClientID,
		RedirectURI:   p.RedirectURI,
		CodeChallenge: p.CodeChallenge,
		Resource:      p.Resource,
		GitHubUserID:  user.ID,
		GitHubLogin:   user.Login,
	})
	if err != nil {
		log.Printf("mcp sign-in: issue code failed: github_id=%d login=%q client=%s: %v", user.ID, user.Login, p.ClientID, err)
		c.errorPage(w, http.StatusInternalServerError, "Internal error.")
		return
	}
	log.Printf("mcp sign-in: github_id=%d login=%q client=%s", user.ID, user.Login, p.ClientID)
	params := url.Values{"code": {code}}
	if p.ClientState != "" {
		params.Set("state", p.ClientState)
	}
	c.redirectToClient(w, r, p.RedirectURI, params)
}

func (c *callback) allowed(id int64) bool {
	for _, a := range c.cfg.GitHubUserIDs {
		if a == id {
			return true
		}
	}
	return false
}

// errRefused marks a sign-in refused for a reason other than a GitHub failure.
type errRefused struct{ reason string }

func (e errRefused) Error() string { return e.reason }

// fetchUser exchanges GitHub's code and reads the signed-in user. The GitHub token
// lives only inside this function: one API call, then it is dropped.
func (c *callback) fetchUser(ctx context.Context, code, verifier string) (githubUser, error) {
	token, err := c.exchange(ctx, code, verifier)
	if err != nil {
		return githubUser{}, err
	}
	return c.readUser(ctx, token)
}

func (c *callback) exchange(ctx context.Context, code, verifier string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	form := url.Values{
		"client_id":     {c.cfg.GitHubClientID},
		"client_secret": {c.cfg.GitHubClientSecret},
		"code":          {code},
		"redirect_uri":  {c.cfg.Issuer() + "/oauth/github/callback"},
		"code_verifier": {verifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.githubTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	body, status, err := c.do(req)
	if err != nil {
		return "", fmt.Errorf("token exchange: %w", err)
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("token exchange: status %d", status)
	}
	var resp struct {
		AccessToken string `json:"access_token"`
		Scope       string `json:"scope"`
		Error       string `json:"error"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", errors.New("token exchange: malformed response")
	}
	if resp.Error != "" {
		return "", fmt.Errorf("token exchange: GitHub error %q", resp.Error)
	}
	if resp.AccessToken == "" {
		return "", errors.New("token exchange: no access token")
	}
	if strings.TrimSpace(resp.Scope) != "" {
		return "", errRefused{reason: fmt.Sprintf("GitHub token has scopes %q", resp.Scope)}
	}
	return resp.AccessToken, nil
}

func (c *callback) readUser(ctx context.Context, token string) (githubUser, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(c.githubAPIURL, "/")+"/user", nil)
	if err != nil {
		return githubUser{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	body, status, err := c.do(req)
	if err != nil {
		return githubUser{}, fmt.Errorf("user lookup: %w", err)
	}
	if status != http.StatusOK {
		return githubUser{}, fmt.Errorf("user lookup: status %d", status)
	}
	var resp struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.ID <= 0 {
		return githubUser{}, errors.New("user lookup: malformed response")
	}
	return githubUser{ID: resp.ID, Login: resp.Login}, nil
}

// do sends req and returns the bounded body. Transport errors are reduced to their
// cause so a URL or header never reaches a log line.
func (c *callback) do(req *http.Request) ([]byte, int, error) {
	resp, err := c.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, githubMaxBody))
	if err != nil {
		return nil, 0, err
	}
	return body, resp.StatusCode, nil
}
