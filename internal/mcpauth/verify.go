package mcpauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/auth"

	"github.com/boldfield/odonian/internal/mcptools"
	"github.com/boldfield/odonian/internal/store"
)

// ResourceMetadataURL is where a client finds the protected resource metadata.
func (c *Config) ResourceMetadataURL() string {
	return c.issuer + "/.well-known/oauth-protected-resource/mcp"
}

// NewVerifier returns the bearer verifier for /mcp. It reads only access tokens, and on every
// request checks the grant's resource and the allowlist; it caches nothing.
func NewVerifier(cfg *Config, st store.MCPCredentialStore) auth.TokenVerifier {
	return func(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
		info, err := st.LookupMCPAccessToken(ctx, token)
		if errors.Is(err, store.ErrMCPTokenNotFound) {
			return nil, auth.ErrInvalidToken
		}
		if err != nil {
			return nil, fmt.Errorf("token lookup failed")
		}
		if info.Resource != cfg.ResourceURL() || !slices.Contains(cfg.GitHubUserIDs, info.GitHubUserID) {
			return nil, auth.ErrInvalidToken
		}
		return &auth.TokenInfo{
			Scopes:     []string{"operator"},
			Expiration: info.ExpiresAt,
			UserID:     strconv.FormatInt(info.GitHubUserID, 10),
			Extra:      map[string]any{mcptools.ExtraLogin: info.GitHubLogin, "client_id": info.ClientID},
		}, nil
	}
}

// mcpHandler serves POST /mcp: Origin is refused before the token is looked at.
func mcpHandler(cfg *Config, st store.MCPCredentialStore) http.Handler {
	bearer := auth.RequireBearerToken(NewVerifier(cfg, st), &auth.RequireBearerTokenOptions{
		ResourceMetadataURL: cfg.ResourceMetadataURL(),
	})
	inner := bearer(mcptools.Handler())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Header["Origin"]; ok {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		inner.ServeHTTP(w, r)
	})
}
