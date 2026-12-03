package mcpauth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/boldfield/odonian/internal/api"
	"github.com/boldfield/odonian/internal/mcptools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// tokenTransport serves requests straight from the handler, as the public host and with the
// bearer token. It avoids a loopback listener, where the SDK's DNS-rebinding guard refuses the
// public Host.
type tokenTransport struct {
	h           http.Handler
	host, token string
}

func (t tokenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Host = t.host
	r.Header.Set("Authorization", "Bearer "+t.token)
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

// mcpEnv serves every registered tool on /mcp behind the real verifier and returns a client
// transport for it.
func mcpEnv(t *testing.T) (*mcp.StreamableClientTransport, *verifyEnv) {
	t.Helper()
	e := newVerifyEnv(t)
	apiServer := api.New(e.st, "static", time.Minute, 5, nil, nil, 999999, false, 500, nil)
	e.h = Wrap(e.cfg, NewMux(e.cfg, e.st, mcptools.NewAdapter(apiServer.MCPHandlers(), nil)))
	_, tok := e.token(t, 123, e.cfg.ResourceURL())
	return &mcp.StreamableClientTransport{
		Endpoint:             e.cfg.ResourceURL(),
		HTTPClient:           &http.Client{Transport: tokenTransport{e.h, e.cfg.Host(), tok}},
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}, e
}

func TestProtocolVersions(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			tr, _ := mcpEnv(t)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
			cs, err := client.Connect(ctx, tr, &mcp.ClientSessionOptions{ProtocolVersion: version})
			if err != nil {
				t.Fatalf("connect with %s: %v", version, err)
			}
			defer cs.Close()
			if got := cs.InitializeResult().ProtocolVersion; got != version {
				t.Errorf("server reported protocol version %q, want %q", got, version)
			}
			tools, err := cs.ListTools(ctx, nil)
			if err != nil {
				t.Fatalf("list tools: %v", err)
			}
			var found bool
			for _, tl := range tools.Tools {
				found = found || tl.Name == "whoami"
			}
			if !found {
				t.Errorf("whoami not listed: %d tools", len(tools.Tools))
			}
			res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "whoami"})
			if err != nil {
				t.Fatalf("call whoami: %v", err)
			}
			if res.IsError {
				t.Fatalf("whoami returned an error: %+v", res.Content)
			}
			sc, _ := res.StructuredContent.(map[string]any)
			if sc["login"] != "octo" || fmt.Sprint(sc["id"]) != "123" {
				t.Errorf("whoami = %v", res.StructuredContent)
			}
		})
	}
}

func TestToolAnnotations(t *testing.T) {
	tr, _ := mcpEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]*mcp.Tool{}
	for _, tl := range tools.Tools {
		listed[tl.Name] = tl
	}

	// Read-only tools; destructive tools. Every other tool must be neither.
	readOnly := []string{"whoami", "list_projects", "list_documents", "list_tasks", "get_task", "get_task_events"}
	destructive := []string{"transition_task", "update_task"}
	writes := []string{"create_document", "create_tasks", "promote_task", "hold_task", "release_task",
		"set_task_priority", "move_task_to_front"}

	check := func(name string, wantRO, wantDestructive bool) {
		tl, ok := listed[name]
		if !ok {
			t.Logf("%s not registered yet; skipped", name)
			return
		}
		delete(listed, name)
		if strings.TrimSpace(tl.Description) == "" {
			t.Errorf("%s: no description", name)
		}
		a := tl.Annotations
		if a == nil {
			t.Errorf("%s: no annotations", name)
			return
		}
		if a.ReadOnlyHint != wantRO {
			t.Errorf("%s: ReadOnlyHint = %v, want %v", name, a.ReadOnlyHint, wantRO)
		}
		// DestructiveHint defaults to true when unset, so a non-destructive tool must set it false.
		gotDestructive := a.DestructiveHint == nil || *a.DestructiveHint
		if wantRO {
			gotDestructive = gotDestructive && !a.ReadOnlyHint // read-only makes the hint meaningless
		}
		if gotDestructive != wantDestructive {
			t.Errorf("%s: destructive = %v, want %v", name, gotDestructive, wantDestructive)
		}
	}
	for _, n := range readOnly {
		check(n, true, false)
	}
	for _, n := range destructive {
		check(n, false, true)
	}
	for _, n := range writes {
		check(n, false, false)
	}
	for n, tl := range listed {
		t.Errorf("tool %s is registered but not in the annotations table (description %q)", n, tl.Description)
	}
}
