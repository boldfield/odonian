package mcpauth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/boldfield/odonian/internal/api"
	"github.com/boldfield/odonian/internal/mcptools"
)

type writeEnv struct {
	e    *verifyEnv
	rest *api.Server
	tok  string
	proj string
	doc  string
}

func newWriteEnv(t *testing.T) *writeEnv {
	t.Helper()
	e := newVerifyEnv(t)
	apiServer := api.New(e.st, "static", time.Minute, 5, nil, nil, 999999, false, 500, nil)
	e.h = Wrap(e.cfg, NewMux(e.cfg, e.st, mcptools.NewAdapter(apiServer.MCPHandlers(), nil)))
	_, tok := e.token(t, 123, e.cfg.ResourceURL())
	w := &writeEnv{e: e, rest: apiServer, tok: tok}
	var p, d map[string]any
	w.restDo(t, "POST", "/projects", `{"name":"p","repo":"r"}`, &p)
	w.proj = p["id"].(string)
	w.restDo(t, "POST", "/projects/"+w.proj+"/documents", `{"kind":"design","title":"D","ref":"D.md"}`, &d)
	w.doc = d["id"].(string)
	return w
}

func (w *writeEnv) restDo(t *testing.T, method, path, body string, out any) int {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer static")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	w.rest.Handler().ServeHTTP(rec, req)
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, rec.Body)
		}
	}
	return rec.Code
}

func (w *writeEnv) task(t *testing.T, title string) string {
	t.Helper()
	var out []map[string]any
	body := fmt.Sprintf(`[{"title":%q,"spec":"s","document_id":%q}]`, title, w.doc)
	if code := w.restDo(t, "POST", "/projects/"+w.proj+"/tasks", body, &out); code != 201 {
		t.Fatalf("create task: %d", code)
	}
	return out[0]["id"].(string)
}

func (w *writeEnv) get(t *testing.T, id string) map[string]any {
	t.Helper()
	var out map[string]any
	w.restDo(t, "GET", "/tasks/"+id, "", &out)
	return out
}

func (w *writeEnv) lastActor(t *testing.T, id string) string {
	t.Helper()
	var evs []map[string]any
	w.restDo(t, "GET", "/tasks/"+id+"/events", "", &evs)
	if len(evs) == 0 {
		t.Fatal("no events")
	}
	return evs[len(evs)-1]["actor"].(string)
}

// tool calls a tool through /mcp and returns isError and the structured content.
func (w *writeEnv) tool(t *testing.T, name, args string) (bool, map[string]any) {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
	req := httptest.NewRequest("POST", "/mcp", bytes.NewReader([]byte(body)))
	req.Host = w.e.cfg.Host()
	req.Header.Set("Authorization", "Bearer "+w.tok)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	w.e.h.ServeHTTP(rec, req)
	var resp struct {
		Result struct {
			IsError           bool           `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
		Error any `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("%s: %v: %s", name, err, rec.Body)
	}
	if resp.Error != nil {
		return true, map[string]any{"rpc_error": resp.Error}
	}
	return resp.Result.IsError, resp.Result.StructuredContent
}

func deps(m map[string]any) []any { d, _ := m["depends_on"].([]any); return d }

func TestUpdateTaskPresence(t *testing.T) {
	w := newWriteEnv(t)
	a, b := w.task(t, "a"), w.task(t, "b")

	if isErr, r := w.tool(t, "update_task", `{"task_id":"`+a+`","depends_on":["`+b+`"],"await_checks":true}`); isErr {
		t.Fatalf("set: %v", r)
	}
	if got := w.get(t, a); len(deps(got)) != 1 || got["await_checks"] != true {
		t.Fatalf("after set: %v", got)
	}
	// Absent fields leave both alone.
	if isErr, r := w.tool(t, "update_task", `{"task_id":"`+a+`","review_models":["opus"]}`); isErr {
		t.Fatalf("review_models: %v", r)
	}
	if got := w.get(t, a); len(deps(got)) != 1 || got["await_checks"] != true {
		t.Errorf("absent fields changed: %v", got)
	}
	// false sets await_checks false and leaves the dependencies.
	if isErr, r := w.tool(t, "update_task", `{"task_id":"`+a+`","await_checks":false}`); isErr {
		t.Fatalf("false: %v", r)
	}
	if got := w.get(t, a); got["await_checks"] != false || len(deps(got)) != 1 {
		t.Errorf("await_checks false: %v", got)
	}
	// [] clears the dependencies.
	if isErr, r := w.tool(t, "update_task", `{"task_id":"`+a+`","depends_on":[]}`); isErr {
		t.Fatalf("clear: %v", r)
	}
	if got := w.get(t, a); len(deps(got)) != 0 {
		t.Errorf("depends_on not cleared: %v", got)
	}
}

func TestUpdateTaskMatchesREST(t *testing.T) {
	w := newWriteEnv(t)
	a, b := w.task(t, "a"), w.task(t, "b")
	c := w.task(t, "c")
	for _, body := range []string{
		`"depends_on":null`, `"await_checks":null`, `"review_models":null`, `"review_models":[]`,
		`"depends_on":"x"`, `"await_checks":"yes"`,
	} {
		var rest map[string]map[string]any
		code := w.restDo(t, "PATCH", "/tasks/"+c, `{`+body+`}`, &rest)
		isErr, got := w.tool(t, "update_task", `{"task_id":"`+a+`",`+body+`}`)
		if !isErr || code != 400 || got["code"] != rest["error"]["code"] || got["message"] != rest["error"]["message"] {
			t.Errorf("%s: tool %v %v, REST %d %v", body, isErr, got, code, rest)
		}
	}
	// Whatever the REST success is, the tool matches.
	w.restDo(t, "PATCH", "/tasks/"+c, `{"depends_on":["`+b+`"]}`, nil)
	w.tool(t, "update_task", `{"task_id":"`+a+`","depends_on":["`+b+`"]}`)
	if !equalJSON(deps(w.get(t, a)), deps(w.get(t, c))) {
		t.Errorf("deps differ: %v vs %v", w.get(t, a), w.get(t, c))
	}
}

func equalJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

func TestUpdateTaskNeedsAField(t *testing.T) {
	w := newWriteEnv(t)
	a := w.task(t, "a")
	for _, args := range []string{`{"task_id":"` + a + `"}`, `{"depends_on":[]}`, `{"task_id":"` + a + `","bogus":1}`} {
		if isErr, r := w.tool(t, "update_task", args); !isErr {
			t.Errorf("%s accepted: %v", args, r)
		}
	}
}

func TestPriorityToolsMatchREST(t *testing.T) {
	w := newWriteEnv(t)
	a, b := w.task(t, "a"), w.task(t, "b")

	isErr, got := w.tool(t, "set_task_priority", `{"task_id":"`+a+`","priority":700,"action_key":"k1","reason":"why"}`)
	if isErr || got["priority"] != float64(700) || got["actor"] != "mcp:octo" || got["replayed"] != false {
		t.Fatalf("set: %v %v", isErr, got)
	}
	if p := w.get(t, a)["priority"]; p != float64(700) {
		t.Errorf("priority = %v", p)
	}
	// A repeat with the same key behaves as the REST endpoint does for a repeat.
	var rest map[string]any
	w.restDo(t, "POST", "/tasks/"+a+"/priority/set", `{"action_key":"k1","priority":700,"actor":"mcp:octo","reason":"why"}`, &rest)
	isErr, got = w.tool(t, "set_task_priority", `{"task_id":"`+a+`","priority":700,"action_key":"k1","reason":"why"}`)
	if isErr || got["replayed"] != true || rest["replayed"] != true {
		t.Errorf("repeat: tool %v %v, REST %v", isErr, got, rest)
	}

	isErr, got = w.tool(t, "move_task_to_front", `{"task_id":"`+b+`","action_key":"k2","reason":"why"}`)
	if isErr || got["actor"] != "mcp:octo" || got["action"] == nil {
		t.Fatalf("front: %v %v", isErr, got)
	}
	isErr, got = w.tool(t, "move_task_to_front", `{"task_id":"`+b+`","action_key":"k2","reason":"why"}`)
	if isErr || got["replayed"] != true {
		t.Errorf("front repeat: %v %v", isErr, got)
	}

	for _, args := range []string{
		`{"task_id":"` + a + `","priority":5,"reason":"r"}`,
		`{"task_id":"` + a + `","priority":5,"action_key":"k3"}`,
		`{"task_id":"` + a + `","priority":5,"action_key":"","reason":"r"}`,
		`{"task_id":"` + a + `","priority":5,"action_key":"k3","reason":""}`,
	} {
		if isErr, r := w.tool(t, "set_task_priority", args); !isErr {
			t.Errorf("set %s accepted: %v", args, r)
		}
	}
	for _, args := range []string{
		`{"task_id":"` + b + `","reason":"r"}`,
		`{"task_id":"` + b + `","action_key":"k4"}`,
	} {
		if isErr, r := w.tool(t, "move_task_to_front", args); !isErr {
			t.Errorf("front %s accepted: %v", args, r)
		}
	}
}

func TestWriteToolsRecordActor(t *testing.T) {
	w := newWriteEnv(t)
	a, b := w.task(t, "a"), w.task(t, "b")
	for name, args := range map[string]string{
		"update_task":        `{"task_id":"` + a + `","depends_on":["` + b + `"],"actor":"root"}`,
		"set_task_priority":  `{"task_id":"` + a + `","priority":600,"action_key":"s","reason":"r"}`,
		"move_task_to_front": `{"task_id":"` + b + `","action_key":"f","reason":"r"}`,
	} {
		task := a
		if name == "move_task_to_front" {
			task = b
		}
		isErr, r := w.tool(t, name, args)
		if name == "update_task" {
			// actor is not an input.
			if !isErr {
				t.Errorf("update_task accepted an actor field: %v", r)
			}
			args = `{"task_id":"` + a + `","depends_on":["` + b + `"]}`
			isErr, r = w.tool(t, name, args)
		}
		if isErr {
			t.Fatalf("%s: %v", name, r)
		}
		if got := w.lastActor(t, task); got != "mcp:octo" {
			t.Errorf("%s: actor = %q", name, got)
		}
	}
}
