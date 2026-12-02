package mcpauth

import (
	"net/http"
	"time"

	"github.com/boldfield/odonian/internal/store"
)

const (
	maxBodyBytes      = 1 << 20
	maxInFlight       = 16
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 30 * time.Second
	writeTimeout      = 60 * time.Second
	idleTimeout       = 120 * time.Second
)

// ServerStore is the persistence the MCP listener needs: the token endpoint and the /mcp verifier.
type ServerStore interface {
	TokenStore
	store.MCPCredentialStore
}

// NewMux builds the MCP listener's mux, serving the token endpoint and /mcp from s. Later tasks add routes here.
func NewMux(cfg *Config, s ServerStore) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	a := newAuthorizer(cfg)
	authorize := http.NewServeMux()
	a.register(authorize)
	mux.Handle("/oauth/authorize", limitByAddr(cfg, newAddrLimiter(), authorize))
	newCallback(a, s).register(mux)
	registerMetadata(mux, cfg)
	token := http.NewServeMux()
	RegisterToken(token, cfg, s)
	mux.Handle("/oauth/token", limitByAddr(cfg, newAddrLimiter(), token))
	mux.Handle("POST /mcp", mcpHandler(cfg, s))
	return mux
}

// Wrap applies the listener-wide limits: at most 16 requests in flight (503 beyond that,
// whatever the request), a Host check (421) and a 1 MB body cap.
func Wrap(cfg *Config, next http.Handler) http.Handler {
	sem := make(chan struct{}, maxInFlight)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		default:
			http.Error(w, "too many requests in flight", http.StatusServiceUnavailable)
			return
		}
		if normalizeHost(r.Host) != cfg.Host() {
			http.Error(w, "misdirected request", http.StatusMisdirectedRequest)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		next.ServeHTTP(w, r)
	})
}

// NewServer returns the MCP http.Server for cfg.
func NewServer(cfg *Config, s ServerStore) *http.Server {
	return &http.Server{
		Addr:              cfg.Addr,
		Handler:           Wrap(cfg, NewMux(cfg, s)),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
	}
}
