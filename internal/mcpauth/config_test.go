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
	required := []string{EnvAddr, EnvPublicURL, EnvGitHubClientID, EnvGitHubSecret, EnvGitHubUserIDs, EnvClients}
	type row struct {
		name string
		set  []string
	}
	var rows []row
	for _, v := range required {
		var rest []string
		for _, o := range required {
			if o != v {
				rest = append(rest, o)
			}
		}
		rows = append(rows, row{"only " + v, []string{v}}, row{"all but " + v, rest})
	}
	for _, tt := range rows {
		t.Run(tt.name, func(t *testing.T) {
			full := validEnv()
			e := map[string]string{}
			set := map[string]bool{}
			for _, v := range tt.set {
				e[v] = full[v]
				set[v] = true
			}
			cfg, err := LoadConfig(envFrom(e))
			if cfg != nil || err == nil {
				t.Fatal("want error")
			}
			for _, v := range required {
				if named := strings.Contains(err.Error(), v); named == set[v] {
					t.Errorf("%s: named=%v set=%v in %q", v, named, set[v], err)
				}
			}
		})
	}
}

func TestLoadConfigHostNormalized(t *testing.T) {
	for _, u := range []string{"https://Odonian-MCP.Example.ts.net", "https://odonian-mcp.example.ts.net:443"} {
		e := validEnv()
		e[EnvPublicURL] = u
		cfg, err := LoadConfig(envFrom(e))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Host() != "odonian-mcp.example.ts.net" || cfg.Issuer() != "https://odonian-mcp.example.ts.net" {
			t.Errorf("%s: host %q issuer %q", u, cfg.Host(), cfg.Issuer())
		}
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
