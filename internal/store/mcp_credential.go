package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// MCP endpoint credentials (docs/features/mcp-server.md, "Stored credentials").
// Tokens and codes are 32 random bytes; only their SHA-256 hashes are stored,
// and a lookup compares by hash. Time comes from the store's clock.

const (
	// MCPGrantLifetime is the absolute lifetime of a grant, however often it is refreshed.
	MCPGrantLifetime = 30 * 24 * time.Hour
	// MCPAccessTokenTTL is the lifetime of an access token.
	MCPAccessTokenTTL = time.Hour
)

// ErrMCPTokenNotFound is returned when a token is unknown, expired, or belongs to
// a grant that is revoked or past its absolute expiry.
var ErrMCPTokenNotFound = errors.New("mcp token not found")

// MCPGrant is one row of mcp_grant as listed to operators.
type MCPGrant struct {
	ID              string
	GitHubUserID    int64
	GitHubLogin     string
	ClientID        string
	Resource        string
	CreatedAt       time.Time
	ExpiresAt       time.Time
	RevokedAt       *time.Time
	RevokedReason   string
	LastRefreshedAt *time.Time // most recent refresh token created for the grant
}

// MCPAccessTokenInfo is what an access-token lookup returns.
type MCPAccessTokenInfo struct {
	GitHubUserID int64
	GitHubLogin  string
	ClientID     string
	Resource     string
	ExpiresAt    time.Time
}

// MCPCredentialStore is the persistence surface for MCP grants and access tokens.
type MCPCredentialStore interface {
	CreateMCPGrant(ctx context.Context, githubUserID int64, login, clientID, resource string) (MCPGrant, error)
	IssueMCPAccessToken(ctx context.Context, grantID string) (string, time.Time, error)
	LookupMCPAccessToken(ctx context.Context, token string) (MCPAccessTokenInfo, error)
	RevokeMCPGrant(ctx context.Context, grantID, reason string) error
	RevokeMCPGrantsExcept(ctx context.Context, githubUserIDs []int64, clientIDs []string, reason string) (int, error)
	ListMCPGrants(ctx context.Context) ([]MCPGrant, error)
	PruneMCPCredentials(ctx context.Context) error
}

// NewMCPSecret returns a random 32-byte token or code as an opaque string.
func NewMCPSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate secret: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// HashMCPSecret returns the hex SHA-256 of a token or code, the form stored in the database.
func HashMCPSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func (s *sqliteStore) CreateMCPGrant(ctx context.Context, githubUserID int64, login, clientID, resource string) (MCPGrant, error) {
	now := s.nowTime()
	g := MCPGrant{
		ID: GenerateID(), GitHubUserID: githubUserID, GitHubLogin: login, ClientID: clientID,
		Resource: resource, CreatedAt: now, ExpiresAt: now.Add(MCPGrantLifetime),
	}
	_, err := s.conn.ExecContext(ctx,
		`INSERT INTO mcp_grant (id, github_user_id, github_login, client_id, resource, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		g.ID, githubUserID, login, clientID, resource, formatTS(g.CreatedAt), formatTS(g.ExpiresAt))
	if err != nil {
		return MCPGrant{}, fmt.Errorf("create mcp grant: %w", err)
	}
	return g, nil
}

func (s *sqliteStore) IssueMCPAccessToken(ctx context.Context, grantID string) (string, time.Time, error) {
	token, err := NewMCPSecret()
	if err != nil {
		return "", time.Time{}, err
	}
	exp := s.nowTime().Add(MCPAccessTokenTTL)
	if _, err := s.conn.ExecContext(ctx,
		`INSERT INTO mcp_access_token (token_hash, grant_id, expires_at) VALUES (?, ?, ?)`,
		HashMCPSecret(token), grantID, formatTS(exp)); err != nil {
		return "", time.Time{}, fmt.Errorf("issue mcp access token: %w", err)
	}
	return token, exp, nil
}

func (s *sqliteStore) LookupMCPAccessToken(ctx context.Context, token string) (MCPAccessTokenInfo, error) {
	now := formatTS(s.nowTime())
	var info MCPAccessTokenInfo
	var exp string
	err := s.conn.QueryRowContext(ctx,
		`SELECT g.github_user_id, g.github_login, g.client_id, g.resource, t.expires_at
		 FROM mcp_access_token t JOIN mcp_grant g ON g.id = t.grant_id
		 WHERE t.token_hash = ? AND t.expires_at > ? AND g.revoked_at IS NULL AND g.expires_at > ?`,
		HashMCPSecret(token), now, now).Scan(&info.GitHubUserID, &info.GitHubLogin, &info.ClientID, &info.Resource, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return MCPAccessTokenInfo{}, ErrMCPTokenNotFound
	}
	if err != nil {
		return MCPAccessTokenInfo{}, fmt.Errorf("lookup mcp access token: %w", err)
	}
	if info.ExpiresAt, err = parseTS(exp); err != nil {
		return MCPAccessTokenInfo{}, fmt.Errorf("parse mcp token expiry: %w", err)
	}
	return info, nil
}

func (s *sqliteStore) RevokeMCPGrant(ctx context.Context, grantID, reason string) error {
	_, err := s.conn.ExecContext(ctx,
		`UPDATE mcp_grant SET revoked_at = ?, revoked_reason = ? WHERE id = ? AND revoked_at IS NULL`,
		formatTS(s.nowTime()), reason, grantID)
	if err != nil {
		return fmt.Errorf("revoke mcp grant: %w", err)
	}
	return nil
}

func (s *sqliteStore) RevokeMCPGrantsExcept(ctx context.Context, githubUserIDs []int64, clientIDs []string, reason string) (int, error) {
	var args = []any{formatTS(s.nowTime()), reason}
	conds := make([]string, 0, 2)
	if len(githubUserIDs) > 0 {
		conds = append(conds, "github_user_id NOT IN ("+placeholders(len(githubUserIDs))+")")
		for _, id := range githubUserIDs {
			args = append(args, id)
		}
	} else {
		conds = append(conds, "1")
	}
	if len(clientIDs) > 0 {
		conds = append(conds, "client_id NOT IN ("+placeholders(len(clientIDs))+")")
		for _, id := range clientIDs {
			args = append(args, id)
		}
	} else {
		conds = append(conds, "1")
	}
	res, err := s.conn.ExecContext(ctx,
		`UPDATE mcp_grant SET revoked_at = ?, revoked_reason = ?
		 WHERE revoked_at IS NULL AND (`+strings.Join(conds, " OR ")+`)`, args...)
	if err != nil {
		return 0, fmt.Errorf("revoke mcp grants: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func (s *sqliteStore) ListMCPGrants(ctx context.Context) ([]MCPGrant, error) {
	rows, err := s.conn.QueryContext(ctx,
		`SELECT id, github_user_id, github_login, client_id, resource, created_at, expires_at,
		        revoked_at, revoked_reason,
		        (SELECT MAX(created_at) FROM mcp_refresh_token r WHERE r.grant_id = mcp_grant.id)
		 FROM mcp_grant ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("list mcp grants: %w", err)
	}
	defer rows.Close()
	out := []MCPGrant{}
	for rows.Next() {
		var g MCPGrant
		var created, expires string
		var revoked, reason, refreshed sql.NullString
		if err := rows.Scan(&g.ID, &g.GitHubUserID, &g.GitHubLogin, &g.ClientID, &g.Resource,
			&created, &expires, &revoked, &reason, &refreshed); err != nil {
			return nil, err
		}
		if g.CreatedAt, err = parseTS(created); err != nil {
			return nil, err
		}
		if g.ExpiresAt, err = parseTS(expires); err != nil {
			return nil, err
		}
		g.RevokedReason = reason.String
		for _, p := range []struct {
			in  sql.NullString
			out **time.Time
		}{{revoked, &g.RevokedAt}, {refreshed, &g.LastRefreshedAt}} {
			if !p.in.Valid {
				continue
			}
			t, err := parseTS(p.in.String)
			if err != nil {
				return nil, err
			}
			*p.out = &t
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *sqliteStore) PruneMCPCredentials(ctx context.Context) error {
	now := formatTS(s.nowTime())
	tx, err := s.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	expired := `(SELECT id FROM mcp_grant WHERE expires_at <= ?)`
	for _, q := range []string{
		`DELETE FROM mcp_access_token WHERE expires_at <= ?`,
		`DELETE FROM mcp_access_token WHERE grant_id IN ` + expired,
		`DELETE FROM mcp_refresh_token WHERE grant_id IN ` + expired,
		`DELETE FROM mcp_auth_code WHERE grant_id IN ` + expired,
		`DELETE FROM mcp_grant WHERE expires_at <= ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, now); err != nil {
			return fmt.Errorf("prune mcp credentials: %w", err)
		}
	}
	return tx.Commit()
}
