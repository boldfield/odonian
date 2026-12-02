package mcpauth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"mime"
	"net/http"
	"slices"
	"time"

	"github.com/boldfield/odonian/internal/store"
)

// Scope is the only OAuth scope; every grant gets it.
const Scope = "operator"

// ReasonCodeReplay is the revocation reason recorded when a used code is presented again.
const ReasonCodeReplay = "code_replay"

// ReasonRefreshReplay is the revocation reason recorded when a used refresh token is presented again.
const ReasonRefreshReplay = "refresh_replay"

// TokenStore is the persistence the token endpoint needs.
type TokenStore interface {
	store.MCPCodeStore
	RevokeMCPGrant(ctx context.Context, grantID, reason string) error
}

// TokenHandler serves POST /oauth/token (docs/features/mcp-server.md, "Token endpoint").
type TokenHandler struct {
	cfg   *Config
	store TokenStore
}

// NewTokenHandler returns the token endpoint handler.
func NewTokenHandler(cfg *Config, s TokenStore) *TokenHandler {
	return &TokenHandler{cfg: cfg, store: s}
}

// RegisterToken adds POST /oauth/token to mux.
func RegisterToken(mux *http.ServeMux, cfg *Config, s TokenStore) {
	mux.Handle("POST /oauth/token", NewTokenHandler(cfg, s))
}

func writeTokenJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeTokenError(w http.ResponseWriter, code, desc string) {
	writeTokenJSON(w, http.StatusBadRequest, map[string]string{"error": code, "error_description": desc})
}

func (h *TokenHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/x-www-form-urlencoded" {
		writeTokenError(w, "invalid_request", "content type must be application/x-www-form-urlencoded")
		return
	}
	if err := r.ParseForm(); err != nil {
		writeTokenError(w, "invalid_request", "malformed request body")
		return
	}
	form := r.PostForm
	for name, vals := range form {
		if len(vals) > 1 {
			writeTokenError(w, "invalid_request", "repeated parameter: "+name)
			return
		}
	}
	switch form.Get("grant_type") {
	case "authorization_code":
		h.authorizationCode(w, r)
	case "refresh_token":
		h.refreshToken(w, r)
	case "":
		writeTokenError(w, "invalid_request", "grant_type is required")
	default:
		writeTokenError(w, "unsupported_grant_type", "grant_type is not supported")
	}
}

func (h *TokenHandler) authorizationCode(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	form := r.PostForm
	code, clientID, verifier := form.Get("code"), form.Get("client_id"), form.Get("code_verifier")
	if code == "" || clientID == "" || verifier == "" {
		writeTokenError(w, "invalid_request", "code, client_id and code_verifier are required")
		return
	}
	info, err := h.store.LookupMCPAuthCode(ctx, code)
	if errors.Is(err, store.ErrMCPTokenNotFound) {
		writeTokenError(w, "invalid_grant", "authorization code is invalid")
		return
	}
	if err != nil {
		log.Printf("mcp token: look up code: %v", err)
		writeTokenJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error", "error_description": "internal error"})
		return
	}
	// Expiry is left to the atomic redeem so that replaying a used, expired code still revokes its grant.
	if subtle.ConstantTimeCompare([]byte(clientID), []byte(info.ClientID)) != 1 ||
		!VerifyS256(verifier, info.CodeChallenge) ||
		(form.Has("resource") && form.Get("resource") != info.Resource) ||
		(form.Has("redirect_uri") && form.Get("redirect_uri") != info.RedirectURI) {
		writeTokenError(w, "invalid_grant", "authorization code is invalid")
		return
	}

	res, err := h.store.RedeemMCPAuthCode(ctx, code)
	if err != nil {
		log.Printf("mcp token: redeem code: %v", err)
		writeTokenJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error", "error_description": "internal error"})
		return
	}
	switch res.Status {
	case store.MCPCodeRedeemed:
		log.Printf("mcp token: issued grant=%s github_id=%d login=%s client=%s", res.GrantID, info.GitHubUserID, info.GitHubLogin, info.ClientID)
		writeTokenJSON(w, http.StatusOK, map[string]any{
			"access_token":  res.AccessToken,
			"token_type":    "Bearer",
			"expires_in":    int(store.MCPAccessTokenTTL / time.Second),
			"refresh_token": res.RefreshToken,
			"scope":         Scope,
		})
	case store.MCPCodeAlreadyUsed:
		if res.GrantID != "" {
			if err := h.store.RevokeMCPGrant(ctx, res.GrantID, ReasonCodeReplay); err != nil {
				log.Printf("mcp token: revoke grant %s after code replay: %v", res.GrantID, err)
			}
		}
		log.Printf("mcp token: code replay grant=%s github_id=%d login=%s client=%s", res.GrantID, info.GitHubUserID, info.GitHubLogin, info.ClientID)
		writeTokenError(w, "invalid_grant", "authorization code is invalid")
	default:
		writeTokenError(w, "invalid_grant", "authorization code is invalid")
	}
}

func (h *TokenHandler) refreshToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	form := r.PostForm
	token, clientID := form.Get("refresh_token"), form.Get("client_id")
	if token == "" || clientID == "" {
		writeTokenError(w, "invalid_request", "refresh_token and client_id are required")
		return
	}
	info, err := h.store.LookupMCPRefreshToken(ctx, token)
	if errors.Is(err, store.ErrMCPTokenNotFound) {
		writeTokenError(w, "invalid_grant", "refresh token is invalid")
		return
	}
	if err != nil {
		log.Printf("mcp token: look up refresh token: %v", err)
		writeTokenJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error", "error_description": "internal error"})
		return
	}
	// A used token is not refused here: the atomic rotate reports the replay so the grant is revoked.
	_, clientConfigured := NewRegistry(h.cfg.Clients).Lookup(clientID)
	if subtle.ConstantTimeCompare([]byte(clientID), []byte(info.ClientID)) != 1 ||
		(form.Has("resource") && form.Get("resource") != info.Resource) ||
		!clientConfigured ||
		!slices.Contains(h.cfg.GitHubUserIDs, info.GitHubUserID) ||
		info.Revoked || info.GrantExpired {
		writeTokenError(w, "invalid_grant", "refresh token is invalid")
		return
	}

	res, err := h.store.RotateMCPRefreshToken(ctx, token)
	if err != nil {
		log.Printf("mcp token: rotate refresh token: %v", err)
		writeTokenJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error", "error_description": "internal error"})
		return
	}
	switch res.Status {
	case store.MCPRotated:
		log.Printf("mcp token: refreshed grant=%s github_id=%d login=%s client=%s", res.GrantID, info.GitHubUserID, info.GitHubLogin, info.ClientID)
		writeTokenJSON(w, http.StatusOK, map[string]any{
			"access_token":  res.AccessToken,
			"token_type":    "Bearer",
			"expires_in":    int(store.MCPAccessTokenTTL / time.Second),
			"refresh_token": res.RefreshToken,
			"scope":         Scope,
		})
	case store.MCPRotateAlreadyUsed:
		if res.GrantID != "" {
			if err := h.store.RevokeMCPGrant(ctx, res.GrantID, ReasonRefreshReplay); err != nil {
				log.Printf("mcp token: revoke grant %s after refresh replay: %v", res.GrantID, err)
				writeTokenJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error", "error_description": "internal error"})
				return
			}
		}
		log.Printf("mcp token: refresh replay grant=%s github_id=%d login=%s client=%s", res.GrantID, info.GitHubUserID, info.GitHubLogin, info.ClientID)
		writeTokenError(w, "invalid_grant", "refresh token is invalid")
	default:
		writeTokenError(w, "invalid_grant", "refresh token is invalid")
	}
}
