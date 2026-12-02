package mcpauth

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/boldfield/odonian/internal/api"
	"github.com/boldfield/odonian/internal/mcptools"
)

func TestListToolsMatchREST(t *testing.T) {
	e := newVerifyEnv(t)
	ctx := context.Background()
	var pid string
	for i := 0; i < 3; i++ {
		p, err := e.st.CreateProject(ctx, "p"+strconv.Itoa(i), "r"+strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		pid = p.ID
	}
	for i := 0; i < 3; i++ {
		if _, err := e.st.CreateDocument(ctx, pid, "feature_spec", "d"+strconv.Itoa(i), "ref"+strconv.Itoa(i), nil); err != nil {
			t.Fatal(err)
		}
	}
	apiServer := api.New(e.st, "static", time.Minute, 5, nil, nil, 999999, false, 500, nil)
	e.h = Wrap(e.cfg, NewMux(e.cfg, e.st, mcptools.NewAdapter(apiServer.MCPHandlers(), nil)))
	_, tok := e.token(t, 123, e.cfg.ResourceURL())

	rest := func(path, key string) []any {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer static")
		rec := httptest.NewRecorder()
		apiServer.Handler().ServeHTTP(rec, req)
		var rows []any
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
			t.Fatalf("%s: %v: %s", path, err, rec.Body)
		}
		return rows
	}
	tool := func(name, args string) map[string]any {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
		req.Host = e.cfg.Host()
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, req)
		var resp struct {
			Result struct {
				IsError           bool           `json:"isError"`
				StructuredContent map[string]any `json:"structuredContent"`
			} `json:"result"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Result.IsError {
			t.Fatalf("%s: %v %s", name, err, rec.Body)
		}
		return resp.Result.StructuredContent
	}

	got := tool("list_projects", `{}`)
	if !reflect.DeepEqual(got["projects"], any(rest("/projects", ""))) || got["has_more"] != false {
		t.Errorf("list_projects = %v", got)
	}
	got = tool("list_projects", `{"limit":2}`)
	if !reflect.DeepEqual(got["projects"], any(rest("/projects?limit=2", ""))) || got["has_more"] != true {
		t.Errorf("list_projects limit 2 = %v", got)
	}
	got = tool("list_documents", `{"project_id":"`+pid+`","limit":3}`)
	if !reflect.DeepEqual(got["documents"], any(rest("/projects/"+pid+"/documents", ""))) || got["has_more"] != false {
		t.Errorf("list_documents = %v", got)
	}
}
