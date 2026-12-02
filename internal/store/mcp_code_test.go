package store

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func issueTestCode(t *testing.T, s Store) string {
	t.Helper()
	code, err := s.IssueMCPAuthCode(context.Background(), MCPAuthCodeParams{
		ClientID: "c1", RedirectURI: "https://cb/x", CodeChallenge: "chal", Resource: "https://x/mcp",
		GitHubUserID: 9, GitHubLogin: "me",
	})
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func countRows(t *testing.T, s Store, table string) int {
	t.Helper()
	var n int
	if err := s.Conn().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMCPCodeIssueAndLookup(t *testing.T) {
	ctx := context.Background()
	s, now := newMCPStore(t)
	code := issueTestCode(t, s)
	info, err := s.LookupMCPAuthCode(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	if info.ClientID != "c1" || info.RedirectURI != "https://cb/x" || info.CodeChallenge != "chal" ||
		info.Resource != "https://x/mcp" || info.GitHubUserID != 9 || info.Used || info.Expired {
		t.Fatalf("info %+v", info)
	}
	if _, err := s.LookupMCPAuthCode(ctx, "nope"); err != ErrMCPTokenNotFound {
		t.Fatalf("unknown: %v", err)
	}
	*now = now.Add(61 * time.Second)
	if info, _ = s.LookupMCPAuthCode(ctx, code); !info.Expired {
		t.Fatal("want expired")
	}
}

func TestMCPRedeem(t *testing.T) {
	ctx := context.Background()
	s, now := newMCPStore(t)

	if r, err := s.RedeemMCPAuthCode(ctx, "unknown"); err != nil || r.Status != MCPCodeUnknown {
		t.Fatalf("unknown: %+v %v", r, err)
	}

	expired := issueTestCode(t, s)
	code := issueTestCode(t, s)
	*now = now.Add(61 * time.Second)
	code2 := issueTestCode(t, s)
	if r, _ := s.RedeemMCPAuthCode(ctx, expired); r.Status != MCPCodeExpired {
		t.Fatalf("expired: %+v", r)
	}
	if r, _ := s.RedeemMCPAuthCode(ctx, code); r.Status != MCPCodeExpired {
		t.Fatalf("expired: %+v", r)
	}
	if countRows(t, s, "mcp_grant") != 0 {
		t.Fatal("expired redeem created a grant")
	}

	first, err := s.RedeemMCPAuthCode(ctx, code2)
	if err != nil || first.Status != MCPCodeRedeemed || first.GrantID == "" || first.AccessToken == "" || first.RefreshToken == "" {
		t.Fatalf("first: %+v %v", first, err)
	}
	if !first.AccessTokenExpires.Equal(now.Add(MCPAccessTokenTTL)) {
		t.Fatalf("expiry %v", first.AccessTokenExpires)
	}
	if info, err := s.LookupMCPAccessToken(ctx, first.AccessToken); err != nil || info.GitHubUserID != 9 || info.ClientID != "c1" {
		t.Fatalf("access: %+v %v", info, err)
	}
	if ri, err := s.LookupMCPRefreshToken(ctx, first.RefreshToken); err != nil || ri.GrantID != first.GrantID || ri.Used {
		t.Fatalf("refresh: %+v %v", ri, err)
	}
	again, err := s.RedeemMCPAuthCode(ctx, code2)
	if err != nil || again.Status != MCPCodeAlreadyUsed || again.GrantID != first.GrantID || again.AccessToken != "" {
		t.Fatalf("again: %+v %v", again, err)
	}
	if countRows(t, s, "mcp_grant") != 1 || countRows(t, s, "mcp_access_token") != 1 || countRows(t, s, "mcp_refresh_token") != 1 {
		t.Fatal("replay created rows")
	}
	if info, _ := s.LookupMCPAuthCode(ctx, code2); !info.Used {
		t.Fatal("want used")
	}
}

func TestMCPRedeemConcurrent(t *testing.T) {
	ctx := context.Background()
	s, _ := newMCPStore(t)
	for i := 0; i < 50; i++ {
		code := issueTestCode(t, s)
		var wg sync.WaitGroup
		res := make([]MCPCodeRedeemResult, 2)
		for j := range res {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r, err := s.RedeemMCPAuthCode(ctx, code)
				if err != nil {
					t.Error(err)
				}
				res[j] = r
			}()
		}
		wg.Wait()
		ok := 0
		for _, r := range res {
			if r.Status == MCPCodeRedeemed {
				ok++
			}
		}
		if ok != 1 {
			t.Fatalf("round %d: %d successes: %+v", i, ok, res)
		}
		if n := countRows(t, s, "mcp_grant"); n != i+1 {
			t.Fatalf("round %d: %d grants", i, n)
		}
	}
}

func redeemForTest(t *testing.T, s Store) MCPCodeRedeemResult {
	t.Helper()
	r, err := s.RedeemMCPAuthCode(context.Background(), issueTestCode(t, s))
	if err != nil || r.Status != MCPCodeRedeemed {
		t.Fatalf("redeem: %+v %v", r, err)
	}
	return r
}

func TestMCPRotate(t *testing.T) {
	ctx := context.Background()
	s, _ := newMCPStore(t)
	if r, err := s.RotateMCPRefreshToken(ctx, "unknown"); err != nil || r.Status != MCPRotateUnknown {
		t.Fatalf("unknown: %+v %v", r, err)
	}
	g := redeemForTest(t, s)
	next, err := s.RotateMCPRefreshToken(ctx, g.RefreshToken)
	if err != nil || next.Status != MCPRotated || next.GrantID != g.GrantID || next.RefreshToken == "" || next.RefreshToken == g.RefreshToken {
		t.Fatalf("rotate: %+v %v", next, err)
	}
	if _, err := s.LookupMCPAccessToken(ctx, next.AccessToken); err != nil {
		t.Fatal(err)
	}
	replay, _ := s.RotateMCPRefreshToken(ctx, g.RefreshToken)
	if replay.Status != MCPRotateAlreadyUsed || replay.GrantID != g.GrantID || replay.RefreshToken != "" {
		t.Fatalf("replay: %+v", replay)
	}
	if countRows(t, s, "mcp_refresh_token") != 2 || countRows(t, s, "mcp_access_token") != 2 {
		t.Fatal("replay issued tokens")
	}
	// The new token is still good.
	if r, _ := s.RotateMCPRefreshToken(ctx, next.RefreshToken); r.Status != MCPRotated {
		t.Fatalf("chain: %+v", r)
	}
}

func TestMCPRotateGrantInvalid(t *testing.T) {
	ctx := context.Background()
	s, now := newMCPStore(t)
	g := redeemForTest(t, s)
	if err := s.RevokeMCPGrant(ctx, g.GrantID, "test"); err != nil {
		t.Fatal(err)
	}
	r, _ := s.RotateMCPRefreshToken(ctx, g.RefreshToken)
	if r.Status != MCPRotateGrantInvalid || r.GrantID != g.GrantID {
		t.Fatalf("revoked: %+v", r)
	}
	if ri, _ := s.LookupMCPRefreshToken(ctx, g.RefreshToken); ri.Used || !ri.Revoked {
		t.Fatalf("info %+v", ri)
	}

	g2 := redeemForTest(t, s)
	*now = now.Add(MCPGrantLifetime + time.Second)
	r, _ = s.RotateMCPRefreshToken(ctx, g2.RefreshToken)
	if r.Status != MCPRotateGrantInvalid {
		t.Fatalf("expired: %+v", r)
	}
	if ri, _ := s.LookupMCPRefreshToken(ctx, g2.RefreshToken); ri.Used || !ri.GrantExpired {
		t.Fatalf("info %+v", ri)
	}
}

func TestMCPRotateConcurrent(t *testing.T) {
	ctx := context.Background()
	s, _ := newMCPStore(t)
	for i := 0; i < 50; i++ {
		g := redeemForTest(t, s)
		var wg sync.WaitGroup
		res := make([]MCPRotateResult, 2)
		for j := range res {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r, err := s.RotateMCPRefreshToken(ctx, g.RefreshToken)
				if err != nil {
					t.Error(err)
				}
				res[j] = r
			}()
		}
		wg.Wait()
		ok := 0
		for _, r := range res {
			if r.Status == MCPRotated {
				ok++
			}
		}
		if ok != 1 {
			t.Fatalf("round %d: %d successes: %+v", i, ok, res)
		}
	}
}

func TestMCPUsedSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "mcp.db")
	open := func() Store {
		s, err := Open(path, defaultTestAllowedModels(), WithClock(func() time.Time { return now }))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	code := issueTestCode(t, s)
	first, _ := s.RedeemMCPAuthCode(ctx, code)
	next, _ := s.RotateMCPRefreshToken(ctx, first.RefreshToken)
	if next.Status != MCPRotated {
		t.Fatalf("rotate %+v", next)
	}
	s.Close()

	s = open()
	defer s.Close()
	if r, _ := s.RedeemMCPAuthCode(ctx, code); r.Status != MCPCodeAlreadyUsed || r.GrantID != first.GrantID {
		t.Fatalf("code: %+v", r)
	}
	if r, _ := s.RotateMCPRefreshToken(ctx, first.RefreshToken); r.Status != MCPRotateAlreadyUsed || r.GrantID != first.GrantID {
		t.Fatalf("refresh: %+v", r)
	}
}

func TestMCPReadsLeaveRedeemable(t *testing.T) {
	ctx := context.Background()
	s, _ := newMCPStore(t)
	code := issueTestCode(t, s)
	for i := 0; i < 3; i++ {
		if _, err := s.LookupMCPAuthCode(ctx, code); err != nil {
			t.Fatal(err)
		}
	}
	g, _ := s.RedeemMCPAuthCode(ctx, code)
	if g.Status != MCPCodeRedeemed {
		t.Fatalf("redeem after lookup: %+v", g)
	}
	for i := 0; i < 3; i++ {
		if _, err := s.LookupMCPRefreshToken(ctx, g.RefreshToken); err != nil {
			t.Fatal(err)
		}
	}
	if r, _ := s.RotateMCPRefreshToken(ctx, g.RefreshToken); r.Status != MCPRotated {
		t.Fatalf("rotate after lookup: %+v", r)
	}
}
