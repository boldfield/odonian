package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"text/tabwriter"
	"time"
)

// mcpGrant mirrors the REST grant view; it never carries a token or hash.
type mcpGrant struct {
	ID              string  `json:"id"`
	GitHubUserID    int64   `json:"github_user_id"`
	GitHubLogin     string  `json:"github_login"`
	ClientID        string  `json:"client_id"`
	CreatedAt       string  `json:"created_at"`
	LastRefreshedAt *string `json:"last_refreshed_at"`
	ExpiresAt       string  `json:"expires_at"`
	RevokedAt       *string `json:"revoked_at"`
	RevokedReason   string  `json:"revoked_reason"`
}

func executeMCP(ctx context.Context, baseURL, token string, jsonOutput bool, args []string, out io.Writer) error {
	if baseURL == "" {
		return fmt.Errorf("ODONIAN_URL environment variable not set")
	}
	if token == "" {
		return fmt.Errorf("ODONIAN_TOKEN environment variable not set")
	}
	if len(args) < 2 || args[0] != "grants" {
		return fmt.Errorf("usage: odonian mcp grants list | odonian mcp grants revoke <id>")
	}
	switch args[1] {
	case "list":
		var grants []mcpGrant
		if err := mcpRequest(ctx, http.MethodGet, baseURL+"/mcp/grants", token, &grants); err != nil {
			return fmt.Errorf("failed to list grants: %w", err)
		}
		if jsonOutput {
			return writeIndentedJSON(out, grants)
		}
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tLOGIN\tGITHUB ID\tCLIENT\tCREATED\tLAST REFRESH\tEXPIRES\tREVOKED")
		for _, g := range grants {
			fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\n", g.ID, g.GitHubLogin, g.GitHubUserID,
				g.ClientID, g.CreatedAt, dash(g.LastRefreshedAt), g.ExpiresAt, dash(g.RevokedAt))
		}
		return w.Flush()
	case "revoke":
		if len(args) != 3 {
			return fmt.Errorf("usage: odonian mcp grants revoke <id>")
		}
		var g mcpGrant
		if err := mcpRequest(ctx, http.MethodDelete, baseURL+"/mcp/grants/"+url.PathEscape(args[2]), token, &g); err != nil {
			return fmt.Errorf("failed to revoke grant: %w", err)
		}
		if jsonOutput {
			return writeIndentedJSON(out, g)
		}
		fmt.Fprintf(out, "revoked grant %s (%s) at %s, reason %s\n", g.ID, g.GitHubLogin, dash(g.RevokedAt), g.RevokedReason)
		return nil
	default:
		return fmt.Errorf("unknown mcp grants command %q", args[1])
	}
}

func dash(s *string) string {
	if s == nil {
		return "-"
	}
	return *s
}

func writeIndentedJSON(out io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal JSON: %w", err)
	}
	fmt.Fprintln(out, string(b))
	return nil
}

func mcpRequest(ctx context.Context, method, target, token string, dst any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("server returned %d: %s", resp.StatusCode, string(body))
	}
	return json.Unmarshal(body, dst)
}
