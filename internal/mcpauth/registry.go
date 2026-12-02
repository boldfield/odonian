package mcpauth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// Registry is the set of pre-registered clients.
type Registry struct {
	clients map[string]Client
}

// NewRegistry builds a registry from the configured clients.
func NewRegistry(clients []Client) *Registry {
	r := &Registry{clients: make(map[string]Client, len(clients))}
	for _, c := range clients {
		r.clients[c.ClientID] = c
	}
	return r
}

// Lookup returns the client with the given client_id.
func (r *Registry) Lookup(clientID string) (Client, bool) {
	c, ok := r.clients[clientID]
	return c, ok
}

// RedirectAllowed reports whether redirectURI is allowed for the client.
func (r *Registry) RedirectAllowed(clientID, redirectURI string) bool {
	c, ok := r.clients[clientID]
	return ok && c.RedirectAllowed(redirectURI)
}

// RedirectAllowed reports whether redirectURI matches one of the client's configured URIs.
func (c Client) RedirectAllowed(redirectURI string) bool {
	for _, configured := range c.RedirectURIs {
		if redirectMatches(configured, redirectURI) {
			return true
		}
	}
	return false
}

// redirectMatches is exact string equality, except that for a configured http URI on
// localhost or 127.0.0.1 the request's port is ignored.
func redirectMatches(configured, requested string) bool {
	if configured == requested {
		return true
	}
	cu, err := url.Parse(configured)
	if err != nil || cu.Scheme != "http" || (cu.Hostname() != "localhost" && cu.Hostname() != "127.0.0.1") {
		return false
	}
	ru, err := url.Parse(requested)
	if err != nil {
		return false
	}
	if cu.User != nil || ru.User != nil || cu.Opaque != "" || ru.Opaque != "" {
		return false
	}
	return ru.Scheme == cu.Scheme &&
		ru.Hostname() == cu.Hostname() &&
		ru.Path == cu.Path &&
		ru.RawPath == cu.RawPath &&
		ru.RawQuery == cu.RawQuery &&
		ru.ForceQuery == cu.ForceQuery &&
		ru.Fragment == cu.Fragment &&
		ru.RawFragment == cu.RawFragment
}

// ErrRepeatedParam is returned by Param when a parameter appears more than once.
var ErrRepeatedParam = errors.New("parameter repeated")

// Param reads a named parameter from the request's query or form. It returns the value
// (empty if absent) and an error if the parameter appears more than once.
func Param(r *http.Request, name string) (string, error) {
	if err := r.ParseForm(); err != nil {
		return "", err
	}
	vals := r.Form[name]
	switch len(vals) {
	case 0:
		return "", nil
	case 1:
		return vals[0], nil
	}
	return "", fmt.Errorf("%w: %s", ErrRepeatedParam, name)
}

// ValidCodeVerifier reports whether v meets RFC 7636 section 4.1: 43 to 128 characters
// from the unreserved set.
func ValidCodeVerifier(v string) bool {
	if len(v) < 43 || len(v) > 128 {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '.', c == '_', c == '~':
		default:
			return false
		}
	}
	return true
}

// VerifyS256 reports whether verifier is well formed and its S256 transform equals the
// stored challenge. The comparison is constant time.
func VerifyS256(verifier, challenge string) bool {
	if !ValidCodeVerifier(verifier) {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) == 1
}
