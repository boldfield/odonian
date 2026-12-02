package api

import (
	"net/http"
	"time"

	"github.com/boldfield/odonian/internal/store"
)

// mcpGrantResponse is the operator view of an MCP grant. It carries no token or token hash.
type mcpGrantResponse struct {
	ID              string     `json:"id"`
	GitHubUserID    int64      `json:"github_user_id"`
	GitHubLogin     string     `json:"github_login"`
	ClientID        string     `json:"client_id"`
	Resource        string     `json:"resource"`
	CreatedAt       time.Time  `json:"created_at"`
	LastRefreshedAt *time.Time `json:"last_refreshed_at"`
	ExpiresAt       time.Time  `json:"expires_at"`
	RevokedAt       *time.Time `json:"revoked_at"`
	RevokedReason   string     `json:"revoked_reason"`
}

func toMCPGrantResponse(g store.MCPGrant) mcpGrantResponse {
	return mcpGrantResponse{
		ID:              g.ID,
		GitHubUserID:    g.GitHubUserID,
		GitHubLogin:     g.GitHubLogin,
		ClientID:        g.ClientID,
		Resource:        g.Resource,
		CreatedAt:       g.CreatedAt,
		LastRefreshedAt: g.LastRefreshedAt,
		ExpiresAt:       g.ExpiresAt,
		RevokedAt:       g.RevokedAt,
		RevokedReason:   g.RevokedReason,
	}
}

func (s *Server) handleListMCPGrants(w http.ResponseWriter, r *http.Request) {
	grants, err := s.store.ListMCPGrants(r.Context())
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "LIST_ERROR", "Failed to list MCP grants")
		return
	}
	out := make([]mcpGrantResponse, 0, len(grants))
	for _, g := range grants {
		out = append(out, toMCPGrantResponse(g))
	}
	s.encodeJSON(w, http.StatusOK, out)
}

func (s *Server) handleRevokeMCPGrant(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	find := func() (*mcpGrantResponse, error) {
		grants, err := s.store.ListMCPGrants(r.Context())
		if err != nil {
			return nil, err
		}
		for _, g := range grants {
			if g.ID == id {
				resp := toMCPGrantResponse(g)
				return &resp, nil
			}
		}
		return nil, nil
	}
	existing, err := find()
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "REVOKE_ERROR", "Failed to revoke MCP grant")
		return
	}
	if existing == nil {
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "MCP grant not found")
		return
	}
	if err := s.store.RevokeMCPGrant(r.Context(), id, "operator"); err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "REVOKE_ERROR", "Failed to revoke MCP grant")
		return
	}
	updated, err := find()
	if err != nil || updated == nil {
		s.errorResponse(w, http.StatusInternalServerError, "REVOKE_ERROR", "Failed to revoke MCP grant")
		return
	}
	s.encodeJSON(w, http.StatusOK, updated)
}
