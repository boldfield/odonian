package mcptools

import (
	"context"
	"testing"
)

func TestWhoamiWithoutTokenInfo(t *testing.T) {
	if _, _, err := whoami(context.Background(), nil, whoamiInput{}); err == nil {
		t.Fatal("whoami succeeded without a verified token")
	}
}
