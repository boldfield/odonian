package mcpauth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func metaCfg(t *testing.T) *Config {
	cfg, err := LoadConfig(envFrom(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func getDoc(t *testing.T, h http.Handler, path string, hdr map[string]string) (map[string]any, string, string) {
	req := httptest.NewRequest("GET", "https://odonian-mcp.example.ts.net"+path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("%s: status %d", path, rec.Code)
	}
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	return m, rec.Header().Get("Content-Type"), rec.Body.String()
}

func strs(s ...string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

func TestMetadataDocuments(t *testing.T) {
	h := NewMux(metaCfg(t), nil, nil)
	base := "https://odonian-mcp.example.ts.net"
	wantRes := map[string]any{
		"resource":                 base + "/mcp",
		"authorization_servers":    strs(base),
		"scopes_supported":         strs("operator"),
		"bearer_methods_supported": strs("header"),
	}
	for _, p := range []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource"} {
		m, ct, _ := getDoc(t, h, p, nil)
		if ct != "application/json" || !reflect.DeepEqual(m, wantRes) {
			t.Errorf("%s: %q %v", p, ct, m)
		}
	}
	wantAS := map[string]any{
		"issuer":                                         base,
		"authorization_endpoint":                         base + "/oauth/authorize",
		"token_endpoint":                                 base + "/oauth/token",
		"response_types_supported":                       strs("code"),
		"grant_types_supported":                          strs("authorization_code", "refresh_token"),
		"code_challenge_methods_supported":               strs("S256"),
		"token_endpoint_auth_methods_supported":          strs("none"),
		"scopes_supported":                               strs("operator"),
		"authorization_response_iss_parameter_supported": true,
	}
	m, ct, _ := getDoc(t, h, "/.well-known/oauth-authorization-server", nil)
	if ct != "application/json" || !reflect.DeepEqual(m, wantAS) {
		t.Errorf("as metadata: %q %v", ct, m)
	}
	for _, k := range []string{"registration_endpoint", "client_id_metadata_document_supported"} {
		if _, ok := m[k]; ok {
			t.Errorf("%s present", k)
		}
	}
}

func TestMetadataIgnoresRequestHeaders(t *testing.T) {
	cfg := metaCfg(t)
	h := Wrap(cfg, NewMux(cfg, nil, nil))
	hdr := map[string]string{"X-Forwarded-Host": "evil.example", "X-Forwarded-Proto": "http", "X-Forwarded-Port": "1", "X-Forwarded-For": "203.0.113.9", "Forwarded": "host=evil.example"}
	paths := []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-authorization-server"}
	hosts := []string{"ODONIAN-MCP.Example.TS.NET", "odonian-mcp.example.ts.net:443"}
	fetch := func(p, host string, hdr map[string]string) (int, string) {
		req := httptest.NewRequest("GET", "https://odonian-mcp.example.ts.net"+p, nil)
		if host != "" {
			req.Host = host
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	for _, p := range paths {
		_, _, plain := getDoc(t, h, p, nil)
		if _, forged := fetch(p, "", hdr); plain != forged {
			t.Errorf("%s differs with forwarded headers", p)
		}
		for _, host := range hosts {
			code, body := fetch(p, host, hdr)
			if code != 200 || body != plain {
				t.Errorf("%s with Host %q: status %d, body differs=%v", p, host, code, body != plain)
			}
		}
		if code, body := fetch(p, "evil.example", nil); code != 421 || strings.Contains(body, "evil.example") {
			t.Errorf("%s foreign Host: status %d", p, code)
		}
	}
}
