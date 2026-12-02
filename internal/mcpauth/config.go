// Package mcpauth holds the configuration, listener and OAuth code for the MCP endpoint.
// See docs/features/mcp-server.md.
package mcpauth

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Environment variable names read by LoadConfig.
const (
	EnvAddr              = "ODONIAN_MCP_ADDR"
	EnvPublicURL         = "ODONIAN_MCP_PUBLIC_URL"
	EnvGitHubClientID    = "ODONIAN_MCP_GITHUB_CLIENT_ID"
	EnvGitHubSecret      = "ODONIAN_MCP_GITHUB_CLIENT_SECRET"
	EnvGitHubUserIDs     = "ODONIAN_MCP_GITHUB_USER_IDS"
	EnvClients           = "ODONIAN_MCP_CLIENTS"
	EnvTrustForwardedFor = "ODONIAN_MCP_TRUST_FORWARDED_FOR"
)

// Client is a pre-registered OAuth client.
type Client struct {
	ClientID     string   `json:"client_id"`
	Name         string   `json:"name"`
	RedirectURIs []string `json:"redirect_uris"`
}

// Config is the validated MCP feature configuration.
type Config struct {
	Addr               string
	PublicURL          string
	GitHubClientID     string
	GitHubClientSecret string
	GitHubUserIDs      []int64
	Clients            []Client
	TrustForwardedFor  bool

	issuer   string
	resource string
	host     string
}

// Issuer is the OAuth issuer: the public URL.
func (c *Config) Issuer() string { return c.issuer }

// ResourceURL is the MCP resource: the public URL plus /mcp.
func (c *Config) ResourceURL() string { return c.resource }

// Host is the host (with port, if any) of the public URL.
func (c *Config) Host() string { return c.host }

// LoadConfig reads the MCP configuration through getenv. It returns (nil, nil) when the
// feature is disabled (no required variable set) and an error when the configuration is
// partial or invalid.
func LoadConfig(getenv func(string) string) (*Config, error) {
	required := []string{EnvAddr, EnvPublicURL, EnvGitHubClientID, EnvGitHubSecret, EnvGitHubUserIDs, EnvClients}
	var missing []string
	for _, name := range required {
		if getenv(name) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) == len(required) {
		return nil, nil
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("MCP configuration incomplete, missing: %s", strings.Join(missing, ", "))
	}

	cfg := &Config{
		Addr:               getenv(EnvAddr),
		GitHubClientID:     getenv(EnvGitHubClientID),
		GitHubClientSecret: getenv(EnvGitHubSecret),
	}

	u, err := url.Parse(getenv(EnvPublicURL))
	if err != nil {
		return nil, fmt.Errorf("%s: %v", EnvPublicURL, err)
	}
	if u.Scheme != "https" || u.Host == "" || u.Hostname() == "" {
		return nil, fmt.Errorf("%s must be an https URL", EnvPublicURL)
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || u.User != nil {
		return nil, fmt.Errorf("%s must be an origin with no path, query or fragment", EnvPublicURL)
	}
	host := normalizeHost(u.Host)
	cfg.PublicURL = "https://" + host
	cfg.issuer = cfg.PublicURL
	cfg.resource = cfg.PublicURL + "/mcp"
	cfg.host = host

	for _, part := range strings.Split(getenv(EnvGitHubUserIDs), ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("%s: %q is not a numeric GitHub user id", EnvGitHubUserIDs, part)
		}
		cfg.GitHubUserIDs = append(cfg.GitHubUserIDs, id)
	}
	if len(cfg.GitHubUserIDs) == 0 {
		return nil, fmt.Errorf("%s must list at least one user id", EnvGitHubUserIDs)
	}

	if err := json.Unmarshal([]byte(getenv(EnvClients)), &cfg.Clients); err != nil {
		return nil, fmt.Errorf("%s is not a valid JSON client list: %v", EnvClients, err)
	}
	if len(cfg.Clients) == 0 {
		return nil, fmt.Errorf("%s must list at least one client", EnvClients)
	}
	seen := map[string]bool{}
	for i, cl := range cfg.Clients {
		if cl.ClientID == "" {
			return nil, fmt.Errorf("%s: client %d has an empty client_id", EnvClients, i)
		}
		if len(cl.RedirectURIs) == 0 {
			return nil, fmt.Errorf("%s: client %q has no redirect_uris", EnvClients, cl.ClientID)
		}
		if seen[cl.ClientID] {
			return nil, fmt.Errorf("%s: duplicate client_id %q", EnvClients, cl.ClientID)
		}
		seen[cl.ClientID] = true
	}

	cfg.TrustForwardedFor = getenv(EnvTrustForwardedFor) == "true"
	return cfg, nil
}

// normalizeHost lowercases a Host value and drops the default https port, so the
// configured host and a client's Host header compare equal.
func normalizeHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(h), ":443")
}
