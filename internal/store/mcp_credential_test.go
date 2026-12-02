package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newMCPStore(t *testing.T) (Store, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s, err := Open(filepath.Join(t.TempDir(), "mcp.db"), defaultTestAllowedModels(), WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, &now
}

func mustMCPGrant(t *testing.T, s Store, user int64, client string) MCPGrant {
	t.Helper()
	g, err := s.CreateMCPGrant(context.Background(), user, "login", client, "https://x/mcp")
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestMCPAccessTokenIssueAndLookup(t *testing.T) {
	ctx := context.Background()
	s, now := newMCPStore(t)
	g := mustMCPGrant(t, s, 7, "c1")
	if !g.ExpiresAt.Equal(g.CreatedAt.Add(30 * 24 * time.Hour)) {
		t.Fatalf("expiry %v", g.ExpiresAt)
	}
	tok, exp, err := s.IssueMCPAccessToken(ctx, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	info, err := s.LookupMCPAccessToken(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	if info.GitHubUserID != 7 || info.GitHubLogin != "login" || info.ClientID != "c1" || info.Resource != "https://x/mcp" || !info.ExpiresAt.Equal(exp) {
		t.Fatalf("info %+v", info)
	}
	if !exp.Equal(now.Add(time.Hour)) {
		t.Fatalf("exp %v", exp)
	}
	if _, err := s.LookupMCPAccessToken(ctx, "nope"); err != ErrMCPTokenNotFound {
		t.Fatalf("unknown: %v", err)
	}
	*now = now.Add(time.Hour)
	if _, err := s.LookupMCPAccessToken(ctx, tok); err != ErrMCPTokenNotFound {
		t.Fatalf("expired: %v", err)
	}
}

func TestMCPAccessTokenRevokedAndGrantExpired(t *testing.T) {
	ctx := context.Background()
	s, now := newMCPStore(t)
	g1, g2 := mustMCPGrant(t, s, 1, "c"), mustMCPGrant(t, s, 2, "c")
	t1, _, _ := s.IssueMCPAccessToken(ctx, g1.ID)
	if err := s.RevokeMCPGrant(ctx, g1.ID, "r"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LookupMCPAccessToken(ctx, t1); err != ErrMCPTokenNotFound {
		t.Fatalf("revoked: %v", err)
	}
	*now = now.Add(30*24*time.Hour - time.Minute)
	t2, _, _ := s.IssueMCPAccessToken(ctx, g2.ID)
	if _, err := s.LookupMCPAccessToken(ctx, t2); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(2 * time.Minute) // token still live (1h), grant past absolute expiry
	if _, err := s.LookupMCPAccessToken(ctx, t2); err != ErrMCPTokenNotFound {
		t.Fatalf("grant expired: %v", err)
	}
}

func TestMCPRefreshTokenNotAcceptedAsAccess(t *testing.T) {
	ctx := context.Background()
	s, now := newMCPStore(t)
	g := mustMCPGrant(t, s, 1, "c")
	rt, _ := NewMCPSecret()
	if _, err := s.Conn().Exec(`INSERT INTO mcp_refresh_token (token_hash, grant_id, created_at) VALUES (?, ?, ?)`,
		HashMCPSecret(rt), g.ID, formatTS(*now)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LookupMCPAccessToken(ctx, rt); err != ErrMCPTokenNotFound {
		t.Fatalf("refresh accepted: %v", err)
	}
	list, _ := s.ListMCPGrants(ctx)
	if len(list) != 1 || list[0].LastRefreshedAt == nil || !list[0].LastRefreshedAt.Equal(*now) {
		t.Fatalf("list %+v", list)
	}
}

func TestMCPRevoke(t *testing.T) {
	ctx := context.Background()
	s, now := newMCPStore(t)
	g := mustMCPGrant(t, s, 1, "c1")
	if err := s.RevokeMCPGrant(ctx, g.ID, "first"); err != nil {
		t.Fatal(err)
	}
	first := *now
	*now = now.Add(time.Minute)
	if err := s.RevokeMCPGrant(ctx, g.ID, "second"); err != nil {
		t.Fatal(err)
	}
	list, _ := s.ListMCPGrants(ctx)
	if list[0].RevokedReason != "first" || !list[0].RevokedAt.Equal(first) {
		t.Fatalf("not idempotent: %+v", list[0])
	}

	s2, _ := newMCPStore(t)
	a, b, c, d := mustMCPGrant(t, s2, 1, "c1"), mustMCPGrant(t, s2, 2, "c1"), mustMCPGrant(t, s2, 1, "c2"), mustMCPGrant(t, s2, 1, "c1")
	_ = d
	n, err := s2.RevokeMCPGrantsExcept(ctx, []int64{1}, []string{"c1"}, "allowlist")
	if err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	list, _ = s2.ListMCPGrants(ctx)
	got := map[string]bool{}
	for _, g := range list {
		got[g.ID] = g.RevokedAt != nil
	}
	if got[a.ID] || !got[b.ID] || !got[c.ID] || got[d.ID] {
		t.Fatalf("revoked set wrong: %v", got)
	}
}

func TestMCPPruneAndNoPlaintext(t *testing.T) {
	ctx := context.Background()
	s, now := newMCPStore(t)
	old := mustMCPGrant(t, s, 1, "c")
	oldTok, _, _ := s.IssueMCPAccessToken(ctx, old.ID)
	if _, err := s.Conn().Exec(`INSERT INTO mcp_refresh_token (token_hash, grant_id, created_at) VALUES ('h', ?, 't')`, old.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Conn().Exec(`INSERT INTO mcp_auth_code (code_hash, client_id, redirect_uri, code_challenge, resource, github_user_id, github_login, expires_at, grant_id)
		VALUES ('ch', 'c', 'u', 'p', 'r', 1, 'l', 't', ?)`, old.ID); err != nil {
		t.Fatal(err)
	}
	// No table holds the token string.
	for _, tbl := range []string{"mcp_grant", "mcp_auth_code", "mcp_access_token", "mcp_refresh_token"} {
		rows, err := s.Conn().Query(`SELECT * FROM ` + tbl)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			rows.Scan(ptrs...)
			for _, v := range vals {
				if strings.Contains(strings.ToLower(toString(v)), strings.ToLower(oldTok)) {
					t.Fatalf("%s contains the token string", tbl)
				}
			}
		}
		rows.Close()
	}

	*now = now.Add(10 * 24 * time.Hour)
	revoked := mustMCPGrant(t, s, 2, "c")
	s.RevokeMCPGrant(ctx, revoked.ID, "r")
	revTok, _, _ := s.IssueMCPAccessToken(ctx, revoked.ID)
	_ = revTok
	*now = now.Add(21 * 24 * time.Hour) // old grant (day 0) is past 30d; revoked (day 10) is not
	if err := s.PruneMCPCredentials(ctx); err != nil {
		t.Fatal(err)
	}
	list, _ := s.ListMCPGrants(ctx)
	if len(list) != 1 || list[0].ID != revoked.ID {
		t.Fatalf("grants after prune: %+v", list)
	}
	for tbl, want := range map[string]int{"mcp_access_token": 0, "mcp_refresh_token": 0, "mcp_auth_code": 0} {
		var n int
		s.Conn().QueryRow(`SELECT COUNT(*) FROM ` + tbl).Scan(&n)
		if n != want {
			t.Fatalf("%s rows = %d", tbl, n)
		}
	}
}

func toString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	}
	return ""
}
