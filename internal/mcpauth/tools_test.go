package mcpauth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/boldfield/odonian/internal/api"
	"github.com/boldfield/odonian/internal/mcptools"
	"github.com/boldfield/odonian/internal/store"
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

func TestTaskToolsMatchREST(t *testing.T) {
	e := newVerifyEnv(t)
	ctx := context.Background()
	p, err := e.st.CreateProject(ctx, "p", "r")
	if err != nil {
		t.Fatal(err)
	}
	d, err := e.st.CreateDocument(ctx, p.ID, "feature_spec", "d", "ref", nil)
	if err != nil {
		t.Fatal(err)
	}
	var inputs []store.TaskInput
	for i := 0; i < 3; i++ {
		inputs = append(inputs, store.TaskInput{Title: "task" + strconv.Itoa(i), Spec: "the spec body " + strconv.Itoa(i), DocumentID: d.ID, Model: "haiku"})
	}
	tasks, err := e.st.CreateTasks(ctx, p.ID, inputs)
	if err != nil {
		t.Fatal(err)
	}
	taskID := tasks[2].ID
	if _, err := e.st.PromoteTask(ctx, taskID); err != nil {
		t.Fatal(err)
	}
	note := "stuck"
	if _, err := e.st.TransitionTask(ctx, taskID, "blocked", &note); err != nil {
		t.Fatal(err)
	}
	apiServer := api.New(e.st, "static", time.Minute, 5, nil, nil, 999999, false, 500, nil)
	e.h = Wrap(e.cfg, NewMux(e.cfg, e.st, mcptools.NewAdapter(apiServer.MCPHandlers(), nil)))
	_, tok := e.token(t, 123, e.cfg.ResourceURL())

	rest := func(path string) any {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer static")
		rec := httptest.NewRecorder()
		apiServer.Handler().ServeHTTP(rec, req)
		var v any
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatalf("%s: %v: %s", path, err, rec.Body)
		}
		return v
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

	got := tool("list_tasks", `{"project_id":"`+p.ID+`","state":"backlog"}`)
	want := rest("/projects/" + p.ID + "/tasks?state=backlog&fields=summary")
	if !reflect.DeepEqual(got["tasks"], want) || got["has_more"] != false || len(got["tasks"].([]any)) != 2 {
		t.Errorf("list_tasks = %v, want %v", got, want)
	}
	if strings.Contains(fmt.Sprint(got["tasks"]), "the spec body") {
		t.Errorf("list_tasks returned a spec body")
	}
	if got = tool("list_tasks", `{"project_id":"`+p.ID+`","state":"backlog","limit":1}`); got["has_more"] != true || len(got["tasks"].([]any)) != 1 {
		t.Errorf("list_tasks limit 1 = %v", got)
	}
	if got = tool("get_task", `{"task_id":"`+taskID+`"}`); !reflect.DeepEqual(any(got), rest("/tasks/"+taskID)) || got["spec"] != "the spec body 2" {
		t.Errorf("get_task = %v", got)
	}
	all := rest("/tasks/" + taskID + "/events?order=desc").([]any)
	got = tool("get_task_events", `{"task_id":"`+taskID+`"}`)
	if !reflect.DeepEqual(got["events"], any(all)) || got["has_more"] != false {
		t.Errorf("get_task_events = %v, want %v", got, all)
	}
	got = tool("get_task_events", `{"task_id":"`+taskID+`","limit":1}`)
	if !reflect.DeepEqual(got["events"], any(all[:1])) || got["has_more"] != (len(all) > 1) {
		t.Errorf("get_task_events limit 1 = %v", got)
	}
}
