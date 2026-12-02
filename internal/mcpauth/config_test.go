package mcpauth

import (
	"strings"
	"testing"
)

func envFrom(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func validEnv() map[string]string {
	return map[string]string{
		EnvAddr:           ":8081",
		EnvPublicURL:      "https://odonian-mcp.example.ts.net",
		EnvGitHubClientID: "cid",
		EnvGitHubSecret:   "secret",
		EnvGitHubUserIDs:  "123, 456",
		EnvClients:        `[{"client_id":"a","name":"A","redirect_uris":["https://a.example/cb"]}]`,
	}
}

func TestLoadConfigDisabled(t *testing.T) {
	cfg, err := LoadConfig(envFrom(map[string]string{EnvTrustForwardedFor: "true"}))
	if cfg != nil || err != nil {
		t.Fatalf("want disabled, got %v %v", cfg, err)
	}
}

func TestLoadConfigComplete(t *testing.T) {
	e := validEnv()
	e[EnvPublicURL] = "https://odonian-mcp.example.ts.net/"
	e[EnvTrustForwardedFor] = "true"
	cfg, err := LoadConfig(envFrom(e))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Issuer() != "https://odonian-mcp.example.ts.net" || cfg.ResourceURL() != "https://odonian-mcp.example.ts.net/mcp" {
		t.Errorf("issuer %q resource %q", cfg.Issuer(), cfg.ResourceURL())
	}
	if len(cfg.GitHubUserIDs) != 2 || cfg.GitHubUserIDs[1] != 456 || !cfg.TrustForwardedFor || cfg.Host() != "odonian-mcp.example.ts.net" {
		t.Errorf("unexpected config %+v", cfg)
	}
}

func TestLoadConfigPartial(t *testing.T) {
	cfg, err := LoadConfig(envFrom(map[string]string{EnvAddr: ":8081"}))
	if cfg != nil || err == nil {
		t.Fatal("want error")
	}
	for _, name := range []string{EnvPublicURL, EnvGitHubClientID, EnvGitHubSecret, EnvGitHubUserIDs, EnvClients} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q does not name %s", err, name)
		}
	}
	if strings.Contains(err.Error(), EnvAddr) {
		t.Errorf("error names the set variable: %v", err)
	}

	e := validEnv()
	delete(e, EnvGitHubSecret)
	_, err = LoadConfig(envFrom(e))
	if err == nil || !strings.Contains(err.Error(), EnvGitHubSecret) {
		t.Errorf("got %v", err)
	}
}

func TestLoadConfigInvalid(t *testing.T) {
	tests := []struct {
		name string
		key  string
		val  string
	}{
		{"http url", EnvPublicURL, "http://x.example"},
		{"url path", EnvPublicURL, "https://x.example/mcp"},
		{"url query", EnvPublicURL, "https://x.example?a=b"},
		{"url fragment", EnvPublicURL, "https://x.example#f"},
		{"no host", EnvPublicURL, "https://"},
		{"empty id list", EnvGitHubUserIDs, " , "},
		{"non-numeric id", EnvGitHubUserIDs, "123,octocat"},
		{"bad json", EnvClients, "{"},
		{"empty clients", EnvClients, "[]"},
		{"empty client id", EnvClients, `[{"client_id":"","redirect_uris":["https://a/cb"]}]`},
		{"no redirect uris", EnvClients, `[{"client_id":"a","redirect_uris":[]}]`},
		{"duplicate clients", EnvClients, `[{"client_id":"a","redirect_uris":["https://a/cb"]},{"client_id":"a","redirect_uris":["https://b/cb"]}]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := validEnv()
			e[tt.key] = tt.val
			cfg, err := LoadConfig(envFrom(e))
			if cfg != nil || err == nil {
				t.Fatalf("want error, got %v %v", cfg, err)
			}
		})
	}
}
