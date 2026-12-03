package mcptools_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"

	"github.com/boldfield/odonian/internal/api"
	"github.com/boldfield/odonian/internal/mcptools"
	"github.com/boldfield/odonian/internal/store"
)

type writeEnv struct {
	st      store.Store
	pid     string
	doc     string
	handler http.Handler
	calls   atomic.Int32 // transition handler invocations
}

func newWriteEnv(t *testing.T) *writeEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "w.db"), []string{"haiku", "sonnet", "opus"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p, err := st.CreateProject(context.Background(), "p", "r")
	if err != nil {
		t.Fatal(err)
	}
	d, err := st.CreateDocument(context.Background(), p.ID, "feature_spec", "d", "ref", nil)
	if err != nil {
		t.Fatal(err)
	}
	e := &writeEnv{st: st, pid: p.ID, doc: d.ID}
	srv := api.New(st, "static", time.Minute, 5, nil, nil, 999999, false, 500, nil)
	handlers := srv.MCPHandlers()
	inner := handlers["POST /tasks/{id}/transition"]
	handlers["POST /tasks/{id}/transition"] = func(w http.ResponseWriter, r *http.Request) {
		e.calls.Add(1)
		inner(w, r)
	}
	verify := func(context.Context, string, *http.Request) (*auth.TokenInfo, error) {
		return &auth.TokenInfo{UserID: "42", Expiration: time.Now().Add(time.Hour),
			Extra: map[string]any{mcptools.ExtraLogin: "octo"}}, nil
	}
	e.handler = auth.RequireBearerToken(verify, nil)(mcptools.Handler(mcptools.NewAdapter(handlers, nil)))
	return e
}

// task creates a task and forces its state and kind.
func (e *writeEnv) task(t *testing.T, state, kind string) string {
	t.Helper()
	ts, err := e.st.CreateTasks(context.Background(), e.pid, []store.TaskInput{{Title: "t", Spec: "s", Model: "haiku", DocumentID: e.doc}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.Conn().Exec("UPDATE task SET state = ?, kind = ? WHERE id = ?", state, kind, ts[0].ID); err != nil {
		t.Fatal(err)
	}
	return ts[0].ID
}

func (e *writeEnv) call(t *testing.T, name, args string) (bool, map[string]any) {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer x")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	var r struct {
		Result struct {
			IsError           bool           `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		t.Fatalf("%s: %v", rec.Body, err)
	}
	return r.Result.IsError, r.Result.StructuredContent
}

func (e *writeEnv) state(t *testing.T, id string) string {
	t.Helper()
	task, err := e.st.GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return task.State
}

func (e *writeEnv) lastActor(t *testing.T, id string) string {
	t.Helper()
	evs, err := e.st.ListEvents(context.Background(), id)
	if err != nil || len(evs) == 0 {
		t.Fatalf("events: %v %v", evs, err)
	}
	return evs[len(evs)-1].Actor
}

func TestPromoteChangesStateAndRecordsActor(t *testing.T) {
	e := newWriteEnv(t)
	id := e.task(t, "backlog", "implement")
	if isErr, v := e.call(t, "promote_task", `{"task_id":"`+id+`"}`); isErr {
		t.Fatal(v)
	}
	if got := e.state(t, id); got != "ready" {
		t.Errorf("state %s", got)
	}
	if got := e.lastActor(t, id); got != "mcp:octo" {
		t.Errorf("actor %s", got)
	}
}

func TestHoldAndRelease(t *testing.T) {
	e := newWriteEnv(t)
	id := e.task(t, "ready", "implement")
	last := func() store.Event {
		evs, err := e.st.ListEvents(context.Background(), id)
		if err != nil || len(evs) == 0 {
			t.Fatalf("events: %v %v", evs, err)
		}
		return evs[len(evs)-1]
	}
	steps := []struct {
		tool, event string
		held        bool
	}{{"hold_task", "task_held", true}, {"release_task", "task_released", false}}
	for _, step := range steps {
		if isErr, v := e.call(t, step.tool, `{"task_id":"`+id+`"}`); isErr {
			t.Fatalf("%s: %v", step.tool, v)
		}
		task, _ := e.st.GetTask(context.Background(), id)
		if task.Held != step.held {
			t.Errorf("%s: held = %v, want %v", step.tool, task.Held, step.held)
		}
		if ev := last(); ev.Kind != step.event || ev.Actor != "mcp:octo" {
			t.Errorf("%s: last event %s by %s", step.tool, ev.Kind, ev.Actor)
		}
	}
}

func TestTransitionAllowedTargets(t *testing.T) {
	e := newWriteEnv(t)
	id := e.task(t, "ready", "implement")
	if isErr, v := e.call(t, "transition_task", `{"task_id":"`+id+`","to":"blocked","note":"n"}`); isErr {
		t.Fatal(v)
	}
	if got := e.state(t, id); got != "blocked" {
		t.Errorf("state %s", got)
	}
	if got := e.lastActor(t, id); got != "mcp:octo" {
		t.Errorf("actor %s", got)
	}
	if isErr, v := e.call(t, "transition_task", `{"task_id":"`+id+`","to":"ready"}`); isErr {
		t.Fatal(v)
	}
	if got := e.state(t, id); got != "ready" {
		t.Errorf("state %s", got)
	}
}

func TestTransitionRefusedTargets(t *testing.T) {
	e := newWriteEnv(t)
	id := e.task(t, "ready", "implement")
	for _, to := range []string{"done", "approved", "in_progress", "review", "superseded"} {
		isErr, v := e.call(t, "transition_task", `{"task_id":"`+id+`","to":"`+to+`"}`)
		if !isErr || v["code"] != "TARGET_NOT_ALLOWED" {
			t.Errorf("%s: %v %v", to, isErr, v)
		}
	}
	if e.calls.Load() != 0 || e.state(t, id) != "ready" {
		t.Errorf("handler called %d times, state %s", e.calls.Load(), e.state(t, id))
	}
}

func TestTransitionRefusedKinds(t *testing.T) {
	e := newWriteEnv(t)
	for _, kind := range []string{"review", "merge"} {
		id := e.task(t, "ready", kind)
		isErr, v := e.call(t, "transition_task", `{"task_id":"`+id+`","to":"blocked"}`)
		if !isErr || v["code"] != "TASK_KIND_NOT_ALLOWED" {
			t.Errorf("%s: %v %v", kind, isErr, v)
		}
		if e.state(t, id) != "ready" {
			t.Errorf("%s task moved", kind)
		}
	}
	if e.calls.Load() != 0 {
		t.Error("handler called")
	}
}

func TestTransitionChecksToReview(t *testing.T) {
	e := newWriteEnv(t)
	id := e.task(t, "checks", "implement")
	if isErr, v := e.call(t, "transition_task", `{"task_id":"`+id+`","to":"review","note":"bypass"}`); isErr {
		t.Fatal(v)
	}
	if got := e.state(t, id); got != "review" {
		t.Errorf("state %s", got)
	}
	if got := e.lastActor(t, id); got != "mcp:octo" {
		t.Errorf("actor %s", got)
	}
}

func TestIllegalPermittedTransitionReturnsRESTError(t *testing.T) {
	e := newWriteEnv(t)
	id := e.task(t, "done", "implement")
	isErr, v := e.call(t, "transition_task", `{"task_id":"`+id+`","to":"ready"}`)
	if !isErr || v["code"] == nil || v["code"] == "TARGET_NOT_ALLOWED" {
		t.Errorf("%v %v", isErr, v)
	}
	if e.calls.Load() != 1 {
		t.Errorf("handler calls %d", e.calls.Load())
	}
}
