package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Authorization codes and refresh tokens (docs/features/mcp-server.md, "Token endpoint").
// Redeem and rotate decide single use by the row count of a conditional UPDATE. They do
// not revoke on replay: they report the replay and the grant id, and the caller revokes
// with RevokeMCPGrant. The read operations never change a row. Used rows are kept.

// MCPAuthCodeTTL is the lifetime of an authorization code.
const MCPAuthCodeTTL = 60 * time.Second

// MCPAuthCodeParams are the values an authorization code is bound to.
type MCPAuthCodeParams struct {
	ClientID      string
	RedirectURI   string
	CodeChallenge string
	Resource      string
	GitHubUserID  int64
	GitHubLogin   string
}

// MCPAuthCodeInfo is what a code lookup returns.
type MCPAuthCodeInfo struct {
	MCPAuthCodeParams
	Used    bool
	Expired bool
}

// MCPCodeRedeemStatus is the outcome of RedeemMCPAuthCode.
type MCPCodeRedeemStatus int

const (
	MCPCodeRedeemed MCPCodeRedeemStatus = iota
	MCPCodeUnknown
	MCPCodeExpired
	MCPCodeAlreadyUsed
)

// MCPCodeRedeemResult is returned by RedeemMCPAuthCode. GrantID is set when Status is
// MCPCodeRedeemed, and, for MCPCodeAlreadyUsed, is the grant the first use created.
type MCPCodeRedeemResult struct {
	Status             MCPCodeRedeemStatus
	GrantID            string
	AccessToken        string
	AccessTokenExpires time.Time
	RefreshToken       string
}

// MCPRefreshInfo is what a refresh token lookup returns.
type MCPRefreshInfo struct {
	GrantID      string
	ClientID     string
	Resource     string
	GitHubUserID int64
	GitHubLogin  string
	Used         bool
	Revoked      bool
	GrantExpired bool
}

// MCPRotateStatus is the outcome of RotateMCPRefreshToken.
type MCPRotateStatus int

const (
	MCPRotated MCPRotateStatus = iota
	MCPRotateUnknown
	MCPRotateAlreadyUsed
	MCPRotateGrantInvalid // grant revoked or past its absolute expiry
)

// MCPRotateResult is returned by RotateMCPRefreshToken. GrantID is set unless the token is unknown.
type MCPRotateResult struct {
	Status             MCPRotateStatus
	GrantID            string
	AccessToken        string
	AccessTokenExpires time.Time
	RefreshToken       string
}

// MCPCodeStore is the persistence surface for authorization codes and refresh tokens.
type MCPCodeStore interface {
	// IssueMCPAuthCode stores a code valid for MCPAuthCodeTTL and returns the code string.
	IssueMCPAuthCode(ctx context.Context, p MCPAuthCodeParams) (string, error)
	// LookupMCPAuthCode reads a code's bound values without changing it. An unknown code
	// returns ErrMCPTokenNotFound.
	LookupMCPAuthCode(ctx context.Context, code string) (MCPAuthCodeInfo, error)
	// RedeemMCPAuthCode marks the code used only if unused and unexpired, and then creates
	// the grant, access token and refresh token, in one transaction. It does not revoke on
	// replay; for MCPCodeAlreadyUsed the caller revokes the returned GrantID.
	RedeemMCPAuthCode(ctx context.Context, code string) (MCPCodeRedeemResult, error)
	// LookupMCPRefreshToken reads a refresh token's grant without changing anything. An
	// unknown token returns ErrMCPTokenNotFound.
	LookupMCPRefreshToken(ctx context.Context, token string) (MCPRefreshInfo, error)
	// RotateMCPRefreshToken marks the token used only if unused and its grant is neither
	// revoked nor expired, and then issues a new access and refresh token on the same grant,
	// in one transaction. It does not revoke on replay; for MCPRotateAlreadyUsed the caller
	// revokes the returned GrantID.
	RotateMCPRefreshToken(ctx context.Context, token string) (MCPRotateResult, error)
}

func (s *sqliteStore) IssueMCPAuthCode(ctx context.Context, p MCPAuthCodeParams) (string, error) {
	code, err := NewMCPSecret()
	if err != nil {
		return "", err
	}
	_, err = s.conn.ExecContext(ctx,
		`INSERT INTO mcp_auth_code (code_hash, client_id, redirect_uri, code_challenge, resource,
		        github_user_id, github_login, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		HashMCPSecret(code), p.ClientID, p.RedirectURI, p.CodeChallenge, p.Resource,
		p.GitHubUserID, p.GitHubLogin, formatTS(s.nowTime().Add(MCPAuthCodeTTL)))
	if err != nil {
		return "", fmt.Errorf("issue mcp auth code: %w", err)
	}
	return code, nil
}

func (s *sqliteStore) LookupMCPAuthCode(ctx context.Context, code string) (MCPAuthCodeInfo, error) {
	var info MCPAuthCodeInfo
	var exp string
	var used sql.NullString
	err := s.conn.QueryRowContext(ctx,
		`SELECT client_id, redirect_uri, code_challenge, resource, github_user_id, github_login, expires_at, used_at
		 FROM mcp_auth_code WHERE code_hash = ?`, HashMCPSecret(code)).
		Scan(&info.ClientID, &info.RedirectURI, &info.CodeChallenge, &info.Resource,
			&info.GitHubUserID, &info.GitHubLogin, &exp, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return MCPAuthCodeInfo{}, ErrMCPTokenNotFound
	}
	if err != nil {
		return MCPAuthCodeInfo{}, fmt.Errorf("lookup mcp auth code: %w", err)
	}
	expires, err := parseTS(exp)
	if err != nil {
		return MCPAuthCodeInfo{}, fmt.Errorf("parse mcp code expiry: %w", err)
	}
	info.Used = used.Valid
	info.Expired = !expires.After(s.nowTime())
	return info, nil
}

func (s *sqliteStore) RedeemMCPAuthCode(ctx context.Context, code string) (MCPCodeRedeemResult, error) {
	hash := HashMCPSecret(code)
	now := s.nowTime()
	tx, err := s.conn.BeginTx(ctx, nil)
	if err != nil {
		return MCPCodeRedeemResult{}, err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx,
		`UPDATE mcp_auth_code SET used_at = ? WHERE code_hash = ? AND used_at IS NULL AND expires_at > ?`,
		formatTS(now), hash, formatTS(now))
	if err != nil {
		return MCPCodeRedeemResult{}, fmt.Errorf("redeem mcp auth code: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return MCPCodeRedeemResult{}, err
	}
	if n == 0 {
		var exp string
		var used, grant sql.NullString
		err := tx.QueryRowContext(ctx,
			`SELECT expires_at, used_at, grant_id FROM mcp_auth_code WHERE code_hash = ?`, hash).Scan(&exp, &used, &grant)
		if errors.Is(err, sql.ErrNoRows) {
			return MCPCodeRedeemResult{Status: MCPCodeUnknown}, nil
		}
		if err != nil {
			return MCPCodeRedeemResult{}, fmt.Errorf("redeem mcp auth code: %w", err)
		}
		if used.Valid {
			return MCPCodeRedeemResult{Status: MCPCodeAlreadyUsed, GrantID: grant.String}, nil
		}
		return MCPCodeRedeemResult{Status: MCPCodeExpired}, nil
	}

	var p MCPAuthCodeParams
	if err := tx.QueryRowContext(ctx,
		`SELECT client_id, resource, github_user_id, github_login FROM mcp_auth_code WHERE code_hash = ?`, hash).
		Scan(&p.ClientID, &p.Resource, &p.GitHubUserID, &p.GitHubLogin); err != nil {
		return MCPCodeRedeemResult{}, fmt.Errorf("redeem mcp auth code: %w", err)
	}
	grantID := GenerateID()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO mcp_grant (id, github_user_id, github_login, client_id, resource, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		grantID, p.GitHubUserID, p.GitHubLogin, p.ClientID, p.Resource,
		formatTS(now), formatTS(now.Add(MCPGrantLifetime))); err != nil {
		return MCPCodeRedeemResult{}, fmt.Errorf("create mcp grant: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_auth_code SET grant_id = ? WHERE code_hash = ?`, grantID, hash); err != nil {
		return MCPCodeRedeemResult{}, fmt.Errorf("record mcp grant on code: %w", err)
	}
	at, exp, rt, err := s.issueMCPTokenPairTx(ctx, tx, grantID, now)
	if err != nil {
		return MCPCodeRedeemResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return MCPCodeRedeemResult{}, err
	}
	return MCPCodeRedeemResult{Status: MCPCodeRedeemed, GrantID: grantID, AccessToken: at, AccessTokenExpires: exp, RefreshToken: rt}, nil
}

func (s *sqliteStore) issueMCPTokenPairTx(ctx context.Context, tx *sql.Tx, grantID string, now time.Time) (access string, exp time.Time, refresh string, err error) {
	if access, err = NewMCPSecret(); err != nil {
		return
	}
	if refresh, err = NewMCPSecret(); err != nil {
		return
	}
	exp = now.Add(MCPAccessTokenTTL)
	if _, err = tx.ExecContext(ctx,
		`INSERT INTO mcp_access_token (token_hash, grant_id, expires_at) VALUES (?, ?, ?)`,
		HashMCPSecret(access), grantID, formatTS(exp)); err != nil {
		err = fmt.Errorf("issue mcp access token: %w", err)
		return
	}
	if _, err = tx.ExecContext(ctx,
		`INSERT INTO mcp_refresh_token (token_hash, grant_id, created_at) VALUES (?, ?, ?)`,
		HashMCPSecret(refresh), grantID, formatTS(now)); err != nil {
		err = fmt.Errorf("issue mcp refresh token: %w", err)
	}
	return
}

type mcpQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (s *sqliteStore) readMCPRefresh(ctx context.Context, q mcpQuerier, token string) (MCPRefreshInfo, error) {
	var info MCPRefreshInfo
	var used, revoked sql.NullString
	var grantExp string
	err := q.QueryRowContext(ctx,
		`SELECT r.grant_id, g.client_id, g.resource, g.github_user_id, g.github_login, r.used_at, g.revoked_at, g.expires_at
		 FROM mcp_refresh_token r JOIN mcp_grant g ON g.id = r.grant_id WHERE r.token_hash = ?`,
		HashMCPSecret(token)).
		Scan(&info.GrantID, &info.ClientID, &info.Resource, &info.GitHubUserID, &info.GitHubLogin, &used, &revoked, &grantExp)
	if errors.Is(err, sql.ErrNoRows) {
		return MCPRefreshInfo{}, ErrMCPTokenNotFound
	}
	if err != nil {
		return MCPRefreshInfo{}, fmt.Errorf("lookup mcp refresh token: %w", err)
	}
	expires, err := parseTS(grantExp)
	if err != nil {
		return MCPRefreshInfo{}, fmt.Errorf("parse mcp grant expiry: %w", err)
	}
	info.Used = used.Valid
	info.Revoked = revoked.Valid
	info.GrantExpired = !expires.After(s.nowTime())
	return info, nil
}

func (s *sqliteStore) LookupMCPRefreshToken(ctx context.Context, token string) (MCPRefreshInfo, error) {
	return s.readMCPRefresh(ctx, s.conn, token)
}

func (s *sqliteStore) RotateMCPRefreshToken(ctx context.Context, token string) (MCPRotateResult, error) {
	hash := HashMCPSecret(token)
	now := s.nowTime()
	tx, err := s.conn.BeginTx(ctx, nil)
	if err != nil {
		return MCPRotateResult{}, err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx,
		`UPDATE mcp_refresh_token SET used_at = ?
		 WHERE token_hash = ? AND used_at IS NULL
		   AND grant_id IN (SELECT id FROM mcp_grant WHERE revoked_at IS NULL AND expires_at > ?)`,
		formatTS(now), hash, formatTS(now))
	if err != nil {
		return MCPRotateResult{}, fmt.Errorf("rotate mcp refresh token: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return MCPRotateResult{}, err
	}
	info, err := s.readMCPRefresh(ctx, tx, token)
	if errors.Is(err, ErrMCPTokenNotFound) {
		return MCPRotateResult{Status: MCPRotateUnknown}, nil
	}
	if err != nil {
		return MCPRotateResult{}, err
	}
	if n == 0 {
		st := MCPRotateAlreadyUsed
		if !info.Used {
			st = MCPRotateGrantInvalid
		}
		return MCPRotateResult{Status: st, GrantID: info.GrantID}, nil
	}
	at, exp, rt, err := s.issueMCPTokenPairTx(ctx, tx, info.GrantID, now)
	if err != nil {
		return MCPRotateResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return MCPRotateResult{}, err
	}
	return MCPRotateResult{Status: MCPRotated, GrantID: info.GrantID, AccessToken: at, AccessTokenExpires: exp, RefreshToken: rt}, nil
}
