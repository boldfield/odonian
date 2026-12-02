package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestMCPServerHelper is re-executed by TestRunServerPartialMCPConfig; it only runs runServer.
func TestMCPServerHelper(t *testing.T) {
	if os.Getenv("ODONIAN_TEST_RUN_SERVER") != "1" {
		t.Skip("helper for TestRunServerPartialMCPConfig")
	}
	runServer()
}

func TestRunServerPartialMCPConfig(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run", "^TestMCPServerHelper$")
	cmd.Env = append(os.Environ(),
		"ODONIAN_TEST_RUN_SERVER=1",
		"ODONIAN_TOKEN=t",
		"ODONIAN_DB="+t.TempDir()+"/x.db",
		"ODONIAN_MCP_ADDR=:0",
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected non-zero exit, output: %s", out)
	}
	for _, name := range []string{"ODONIAN_MCP_PUBLIC_URL", "ODONIAN_MCP_GITHUB_CLIENT_ID", "ODONIAN_MCP_GITHUB_CLIENT_SECRET", "ODONIAN_MCP_GITHUB_USER_IDS", "ODONIAN_MCP_CLIENTS"} {
		if !strings.Contains(string(out), name) {
			t.Errorf("output does not name %s: %s", name, out)
		}
	}
}
