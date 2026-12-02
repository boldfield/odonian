package mcpauth

import (
	"encoding/json"
	"net/http"
)

const scopeOperator = "operator"

// registerMetadata adds the OAuth discovery documents. They are built once from the
// configuration, never from the request.
func registerMetadata(mux *http.ServeMux, cfg *Config) {
	resource := mustJSON(map[string]any{
		"resource":                 cfg.ResourceURL(),
		"authorization_servers":    []string{cfg.Issuer()},
		"scopes_supported":         []string{scopeOperator},
		"bearer_methods_supported": []string{"header"},
	})
	server := mustJSON(map[string]any{
		"issuer":                                         cfg.Issuer(),
		"authorization_endpoint":                         cfg.Issuer() + "/oauth/authorize",
		"token_endpoint":                                 cfg.Issuer() + "/oauth/token",
		"response_types_supported":                       []string{"code"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"scopes_supported":                               []string{scopeOperator},
		"authorization_response_iss_parameter_supported": true,
	})
	serve := func(doc []byte) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(doc)
		}
	}
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", serve(resource))
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", serve(resource))
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", serve(server))
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
