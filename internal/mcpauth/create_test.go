package mcpauth

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/boldfield/odonian/internal/api"
	"github.com/boldfield/odonian/internal/mcptools"
	"github.com/boldfield/odonian/internal/store"
)

// createEnv is a verify environment whose /mcp serves the REST-backed tools.
type createEnv struct {
	*verifyEnv
	api *api.Server
	tok string
}

func newCreateEnv(t *testing.T) *createEnv {
	e := newVerifyEnv(t)
	apiServer := api.New(e.st, "static", time.Minute, 5, nil, nil, 999999, false, 500, nil)
	e.h = Wrap(e.cfg, NewMux(e.cfg, e.st, mcptools.NewAdapter(apiServer.MCPHandlers(), nil)))
	_, tok := e.token(t, 123, e.cfg.ResourceURL())
	return &createEnv{verifyEnv: e, api: apiServer, tok: tok}
}

func (e *createEnv) tool(t *testing.T, name, args string) (bool, map[string]any) {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
	req.Host = e.cfg.Host()
	req.Header.Set("Authorization", "Bearer "+e.tok)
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
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("%s: %v %s", name, err, rec.Body)
	}
	return resp.Result.IsError, resp.Result.StructuredContent
}

func (e *createEnv) rest(t *testing.T, path, body string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer static")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.api.Handler().ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func newProjectWithDoc(t *testing.T, st store.Store) (pid, did string) {
	t.Helper()
	ctx := context.Background()
	p, err := st.CreateProject(ctx, "p", "r")
	if err != nil {
		t.Fatal(err)
	}
	d, err := st.CreateDocument(ctx, p.ID, "feature_spec", "d", "ref", nil)
	if err != nil {
		t.Fatal(err)
	}
	return p.ID, d.ID
}

// normalized returns a project's tasks with ids, timestamps and project/document ids removed;
// dependencies are shown as the titles of the tasks they name.
func normalized(t *testing.T, st store.Store, pid string) []map[string]any {
	t.Helper()
	ctx := context.Background()
	tasks, err := st.ListTasks(ctx, pid, store.TaskListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	titles := map[string]string{}
	for _, tk := range tasks {
		titles[tk.ID] = tk.Title
	}
	var out []map[string]any
	for _, tk := range tasks {
		full, err := st.GetTask(ctx, tk.ID)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(full)
		var m map[string]any
		json.Unmarshal(b, &m)
		var deps []string
		for _, d := range full.DependsOn {
			deps = append(deps, titles[d])
		}
		sort.Strings(deps)
		m["depends_on"] = deps
		for _, k := range []string{"id", "project_id", "document_id", "topic_anchor_id", "created_at", "updated_at"} {
			delete(m, k)
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["title"].(string) < out[j]["title"].(string) })
	return out
}

const batchJSON = `[
 {"key":"a","title":"A","spec":"do a","model":"haiku"},
 {"key":"b","title":"B","spec":"do b","model":"sonnet","depends_on":["a"],"review_models":["opus"],"escalate":false},
 {"key":"c","title":"C","spec":"do c","model":"opus","depends_on":["a","b"],"track":"build","priority":700}
]`

func TestCreateToolsMatchREST(t *testing.T) {
	e := newCreateEnv(t)
	pid, _ := newProjectWithDoc(t, e.st)

	isErr, out := e.tool(t, "create_document", `{"project_id":"`+pid+`","kind":"design","title":"T","ref":"docs/x.md","commit":"abc123"}`)
	if isErr {
		t.Fatalf("create_document: %v %v", isErr, out)
	}
	if id, ok := out["id"].(string); !ok || id == "" {
		t.Fatalf("create_document returned no id: %v", out)
	}
	docs, _ := e.st.ListDocuments(context.Background(), pid, nil)
	if len(docs) != 2 {
		t.Fatalf("documents = %d", len(docs))
	}
	var did string
	for _, d := range docs {
		if d.Kind == "design" {
			did = d.ID
		}
	}

	var items []map[string]any
	json.Unmarshal([]byte(batchJSON), &items)
	for _, it := range items {
		it["document_id"] = did
	}
	b, _ := json.Marshal(items)
	isErr, out = e.tool(t, "create_tasks", `{"project_id":"`+pid+`","tasks":`+string(b)+`}`)
	if isErr || len(out["tasks"].([]any)) != 3 {
		t.Fatalf("create_tasks: %v %v", isErr, out)
	}

	// The same batch through REST on a second database.
	st2, err := store.Open(filepath.Join(t.TempDir(), "r.db"), []string{"haiku", "sonnet", "opus"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st2.Close() })
	api2 := &createEnv{api: api.New(st2, "static", time.Minute, 5, nil, nil, 999999, false, 500, nil)}
	pid2, _ := newProjectWithDoc(t, st2)
	if code, body := api2.rest(t, "/projects/"+pid2+"/documents", `{"kind":"design","title":"T","ref":"docs/x.md","commit":"abc123"}`); code != 201 {
		t.Fatalf("rest create document: %d %s", code, body)
	}
	docs2, _ := st2.ListDocuments(context.Background(), pid2, nil)
	var d2 store.Document
	for _, d := range docs2 {
		if d.Kind == "design" {
			d2 = d
		}
	}
	for _, d := range docs {
		if d.ID != did {
			continue
		}
		if d.Kind != d2.Kind || d.Title != d2.Title || d.Ref != d2.Ref || d.Commit == nil || d2.Commit == nil || *d.Commit != *d2.Commit || *d.Commit != "abc123" {
			t.Errorf("tool document %+v differs from REST document %+v", d, d2)
		}
	}
	for _, it := range items {
		it["document_id"] = d2.ID
	}
	b, _ = json.Marshal(items)
	if code, body := api2.rest(t, "/projects/"+pid2+"/tasks", string(b)); code != 201 {
		t.Fatalf("rest create: %d %s", code, body)
	}

	got, want := normalized(t, e.st, pid), normalized(t, st2, pid2)
	if len(got) != 3 || !reflect.DeepEqual(got, want) {
		t.Errorf("tool tasks differ from REST:\n got %v\nwant %v", got, want)
	}
}

func TestCreateTasksRESTErrorIsToolError(t *testing.T) {
	e := newCreateEnv(t)
	pid, _ := newProjectWithDoc(t, e.st)
	isErr, out := e.tool(t, "create_tasks", `{"project_id":"`+pid+`","tasks":[{"title":"x","spec":"s","model":"nonesuch"}]}`)
	if !isErr || out["code"] == nil || out["code"] == "" {
		t.Fatalf("want isError with REST code, got %v %v", isErr, out)
	}
	_, body := e.rest(t, "/projects/"+pid+"/tasks", `[{"title":"x","spec":"s","model":"nonesuch"}]`)
	var rest struct{ Error struct{ Code string } }
	json.Unmarshal(body, &rest)
	if out["code"] != rest.Error.Code {
		t.Errorf("code = %v, REST says %q", out["code"], rest.Error.Code)
	}
}

func TestCreateTasksStoresFlags(t *testing.T) {
	e := newCreateEnv(t)
	pid, did := newProjectWithDoc(t, e.st)
	isErr, out := e.tool(t, "create_tasks", `{"project_id":"`+pid+`","tasks":[{"title":"x","spec":"s","model":"haiku","document_id":"`+did+`","agent_merge":true,"await_checks":true,"track":"build"}]}`)
	if isErr {
		t.Fatalf("create_tasks: %v", out)
	}
	id := out["tasks"].([]any)[0].(map[string]any)["id"].(string)
	tk, err := e.st.GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !tk.AgentMerge || !tk.AwaitChecks || tk.Track != "build" {
		t.Errorf("stored agent_merge=%v await_checks=%v track=%q", tk.AgentMerge, tk.AwaitChecks, tk.Track)
	}
}

func TestCreateTasksElevenIsInputError(t *testing.T) {
	e := newCreateEnv(t)
	pid, did := newProjectWithDoc(t, e.st)
	var items []string
	for i := 0; i < 11; i++ {
		items = append(items, `{"title":"x","spec":"s","model":"haiku","document_id":"`+did+`"}`)
	}
	isErr, _ := e.tool(t, "create_tasks", `{"project_id":"`+pid+`","tasks":[`+strings.Join(items, ",")+`]}`)
	if !isErr {
		t.Fatal("eleven tasks accepted")
	}
	if tasks, _ := e.st.ListTasks(context.Background(), pid, store.TaskListFilter{}); len(tasks) != 0 {
		t.Errorf("created %d tasks", len(tasks))
	}
}
