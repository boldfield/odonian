package mcpauth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"mime"
	"net/http"
	"time"

	"github.com/boldfield/odonian/internal/store"
)

// Scope is the only OAuth scope; every grant gets it.
const Scope = "operator"

// ReasonCodeReplay is the revocation reason recorded when a used code is presented again.
const ReasonCodeReplay = "code_replay"

// TokenStore is the persistence the token endpoint needs.
type TokenStore interface {
	store.MCPCodeStore
	RevokeMCPGrant(ctx context.Context, grantID, reason string) error
}

// TokenHandler serves POST /oauth/token (docs/features/mcp-server.md, "Token endpoint").
type TokenHandler struct {
	store TokenStore
}

// NewTokenHandler returns the token endpoint handler.
func NewTokenHandler(s TokenStore) *TokenHandler {
	return &TokenHandler{store: s}
}

// RegisterToken adds POST /oauth/token to mux.
func RegisterToken(mux *http.ServeMux, s TokenStore) {
	mux.Handle("POST /oauth/token", NewTokenHandler(s))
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
