package mcpauth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"
)

const (
	// SessionCookieName is the cookie that ties a consent to a sign-in.
	SessionCookieName = "__Host-odonian_oauth"

	pendingTTL = 10 * time.Minute
	// maxPending bounds the in-memory pending-request store.
	maxPending = 100
	randBytes  = 32
)

// ErrPendingFull is returned by Create when the store holds the maximum number
// of unexpired pending requests; handlers turn it into 503.
var ErrPendingFull = errors.New("mcpauth: too many pending authorization requests")

// Pending is one authorization request awaiting consent and sign-in. Its
// fields hold secrets; never log or return them.
type Pending struct {
	ClientID      string
	RedirectURI   string
	ClientState   string
	CodeChallenge string
	Resource      string

	SessionID string
	CSRFToken string
	Consented bool

	UpstreamState    string
	UpstreamVerifier string

	CreatedAt time.Time
}

// PendingParams are the validated authorize parameters a request starts with.
type PendingParams struct {
	ClientID      string
	RedirectURI   string
	ClientState   string
	CodeChallenge string
	Resource      string
}

// PendingStore holds pending requests in memory. It is safe for concurrent use.
type PendingStore struct {
	now func() time.Time

	mu         sync.Mutex
	bySession  map[string]*Pending
	byUpstream map[string]*Pending
}

// NewPendingStore returns an empty store. A nil now uses time.Now.
func NewPendingStore(now func() time.Time) *PendingStore {
	if now == nil {
		now = time.Now
	}
	return &PendingStore{
		now:        now,
		bySession:  make(map[string]*Pending),
		byUpstream: make(map[string]*Pending),
	}
}

func randomToken() (string, error) {
	b := make([]byte, randBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("mcpauth: random: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (s *PendingStore) expired(p *Pending, now time.Time) bool {
	return !now.Before(p.CreatedAt.Add(pendingTTL))
}

// remove drops p from both indexes. Caller holds mu.
func (s *PendingStore) remove(p *Pending) {
	delete(s.bySession, p.SessionID)
	if p.UpstreamState != "" {
		delete(s.byUpstream, p.UpstreamState)
	}
}

// Create stores a new pending request and returns its session id. Expired
// requests are evicted first; if the store is still full it returns
// ErrPendingFull.
func (s *PendingStore) Create(params PendingParams) (string, error) {
	sid, err := randomToken()
	if err != nil {
		return "", err
	}
	csrf, err := randomToken()
	if err != nil {
		return "", err
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.bySession {
		if s.expired(p, now) {
			s.remove(p)
		}
	}
	if len(s.bySession) >= maxPending {
		return "", ErrPendingFull
	}
	s.bySession[sid] = &Pending{
		ClientID:      params.ClientID,
		RedirectURI:   params.RedirectURI,
		ClientState:   params.ClientState,
		CodeChallenge: params.CodeChallenge,
		Resource:      params.Resource,
		SessionID:     sid,
		CSRFToken:     csrf,
		CreatedAt:     now,
	}
	return sid, nil
}

// Get returns a copy of the unexpired pending request for sessionID.
func (s *PendingStore) Get(sessionID string) (Pending, bool) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.bySession[sessionID]
	if !ok {
		return Pending{}, false
	}
	if s.expired(p, now) {
		s.remove(p)
		return Pending{}, false
	}
	return *p, true
}

// MarkConsented records consent on the request and a fresh upstream state and
// PKCE verifier, returning the updated copy. Calling it again replaces the
// previous upstream state.
func (s *PendingStore) MarkConsented(sessionID string) (Pending, error) {
	state, err := randomToken()
	if err != nil {
		return Pending{}, err
	}
	verifier, err := randomToken()
	if err != nil {
		return Pending{}, err
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.bySession[sessionID]
	if !ok {
		return Pending{}, errors.New("mcpauth: no such pending request")
	}
	if s.expired(p, now) {
		s.remove(p)
		return Pending{}, errors.New("mcpauth: no such pending request")
	}
	if p.UpstreamState != "" {
		delete(s.byUpstream, p.UpstreamState)
	}
	p.Consented = true
	p.UpstreamState = state
	p.UpstreamVerifier = verifier
	s.byUpstream[state] = p
	return *p, nil
}

// TakeByUpstreamState returns the consented, unexpired request that upstream
// state names and removes it, so it can be used once.
func (s *PendingStore) TakeByUpstreamState(state string) (Pending, bool) {
	if state == "" {
		return Pending{}, false
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.byUpstream[state]
	if !ok {
		return Pending{}, false
	}
	s.remove(p)
	if !p.Consented || s.expired(p, now) {
		return Pending{}, false
	}
	return *p, true
}

// Delete removes the pending request for sessionID, if any.
func (s *PendingStore) Delete(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.bySession[sessionID]; ok {
		s.remove(p)
	}
}

// SetSessionCookie sets the session cookie holding sessionID.
func SetSessionCookie(w http.ResponseWriter, sessionID string) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    sessionID,
		Path:     "/",
		MaxAge:   int(pendingTTL / time.Second),
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearSessionCookie expires the session cookie.
func ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// SessionIDFromRequest returns the session id in the request's cookie.
func SessionIDFromRequest(r *http.Request) (string, bool) {
	c, err := r.Cookie(SessionCookieName)
	if err != nil || c.Value == "" {
		return "", false
	}
	return c.Value, true
}

// CSRFTokenValid compares a submitted token with the request's token in
// constant time.
func CSRFTokenValid(p Pending, submitted string) bool {
	if p.CSRFToken == "" || submitted == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(p.CSRFToken), []byte(submitted)) == 1
}

// TakeForCallback returns and removes the consented, unexpired request that the
// session cookie names, but only if upstreamState is the state recorded on it.
// A request that does not match is left untouched, so another browser's
// request cannot be consumed by a stray or forged callback.
func (s *PendingStore) TakeForCallback(sessionID, upstreamState string) (Pending, bool) {
	if sessionID == "" || upstreamState == "" {
		return Pending{}, false
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.bySession[sessionID]
	if !ok {
		return Pending{}, false
	}
	if s.expired(p, now) {
		s.remove(p)
		return Pending{}, false
	}
	if !p.Consented || subtle.ConstantTimeCompare([]byte(p.UpstreamState), []byte(upstreamState)) != 1 {
		return Pending{}, false
	}
	s.remove(p)
	return *p, true
}
