package mcpauth

import (
	"context"
	"log"
	"time"

	"github.com/boldfield/odonian/internal/store"
)

// MaintenanceStore is the persistence startup maintenance needs.
type MaintenanceStore interface {
	RevokeMCPGrantsExcept(ctx context.Context, githubUserIDs []int64, clientIDs []string, reason string) (int, error)
	PruneMCPCredentials(ctx context.Context) error
}

var _ MaintenanceStore = store.MCPCredentialStore(nil)

// RevokeUnconfigured revokes every grant whose GitHub user id or client id is no longer configured.
func RevokeUnconfigured(ctx context.Context, cfg *Config, st MaintenanceStore) (int, error) {
	clientIDs := make([]string, 0, len(cfg.Clients))
	for _, c := range cfg.Clients {
		clientIDs = append(clientIDs, c.ClientID)
	}
	return st.RevokeMCPGrantsExcept(ctx, cfg.GitHubUserIDs, clientIDs, "no longer configured")
}

// StartMaintenance revokes grants that are no longer configured, logs how many, prunes
// credentials, and then prunes every interval until ctx is done. Startup failures are fatal.
func StartMaintenance(ctx context.Context, cfg *Config, st MaintenanceStore, interval time.Duration) {
	n, err := RevokeUnconfigured(ctx, cfg, st)
	if err != nil {
		log.Fatalf("failed to revoke unconfigured MCP grants: %v", err)
	}
	log.Printf("revoked %d MCP grants no longer configured", n)
	if err := st.PruneMCPCredentials(ctx); err != nil {
		log.Fatalf("failed to prune MCP credentials: %v", err)
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := st.PruneMCPCredentials(ctx); err != nil {
					log.Printf("MCP credential prune failed: %v", err)
				}
			}
		}
	}()
}
