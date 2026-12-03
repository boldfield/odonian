package mcpauth

import (
	"fmt"
	"testing"
)

// lastEvent returns the kind and actor of the task's newest event.
func (w *writeEnv) lastEvent(t *testing.T, id string) (string, string) {
	t.Helper()
	var evs []map[string]any
	w.restDo(t, "GET", "/tasks/"+id+"/events", "", &evs)
	if len(evs) == 0 {
		t.Fatal("no events")
	}
	e := evs[len(evs)-1]
	return e["kind"].(string), e["actor"].(string)
}

// inChecks creates a task with await_checks set and drives it through claim and submit into checks.
func (w *writeEnv) inChecks(t *testing.T) string {
	t.Helper()
	var out []map[string]any
	body := fmt.Sprintf(`[{"title":"c","spec":"s","document_id":%q,"await_checks":true}]`, w.doc)
	if code := w.restDo(t, "POST", "/projects/"+w.proj+"/tasks", body, &out); code != 201 {
		t.Fatalf("create task: %d", code)
	}
	id, model := out[0]["id"].(string), out[0]["model"].(string)
	w.restDo(t, "POST", "/tasks/"+id+"/promote", "", nil)
	if code := w.restDo(t, "POST", "/tasks/"+id+"/claim", `{"agent_id":"a1","model":"`+model+`"}`, nil); code != 200 {
		t.Fatalf("claim: %d", code)
	}
	if code := w.restDo(t, "POST", "/tasks/"+id+"/submit",
		`{"agent_id":"a1","result":"r","links":[{"kind":"pr","value":"https://github.com/o/r/pull/1"}]}`, nil); code != 200 {
		t.Fatalf("submit: %d", code)
	}
	if s := w.get(t, id)["state"]; s != "checks" {
		t.Fatalf("state = %v, want checks", s)
	}
	return id
}

func TestPromoteTask(t *testing.T) {
	w := newWriteEnv(t)
	a, b := w.task(t, "a"), w.task(t, "b")
	if code := w.restDo(t, "POST", "/tasks/"+b+"/promote", "", nil); code != 200 {
		t.Fatalf("REST promote: %d", code)
	}
	isErr, got := w.tool(t, "promote_task", `{"task_id":"`+a+`"}`)
	if isErr || got["state"] != "ready" || got["state"] != w.get(t, b)["state"] {
		t.Fatalf("promote: %v %v", isErr, got)
	}
	if kind, actor := w.lastEvent(t, a); actor != "mcp:octo" {
		t.Errorf("event %s actor = %q", kind, actor)
	}
	// Promoting again is refused as REST refuses it.
	var rest map[string]map[string]any
	code := w.restDo(t, "POST", "/tasks/"+b+"/promote", "", &rest)
	isErr, got = w.tool(t, "promote_task", `{"task_id":"`+a+`"}`)
	if !isErr || code < 400 || got["code"] != rest["error"]["code"] {
		t.Errorf("repeat: tool %v %v, REST %d %v", isErr, got, code, rest)
	}
}

func TestHoldAndRelease(t *testing.T) {
	w := newWriteEnv(t)
	a := w.task(t, "a")

	isErr, got := w.tool(t, "hold_task", `{"task_id":"`+a+`"}`)
	if isErr || got["held"] != true {
		t.Fatalf("hold: %v %v", isErr, got)
	}
	if held := w.get(t, a)["held"]; held != true {
		t.Errorf("after hold: held = %v", held)
	}
	if kind, actor := w.lastEvent(t, a); kind != "task_held" || actor != "mcp:octo" {
		t.Errorf("after hold: event %s by %q", kind, actor)
	}

	isErr, got = w.tool(t, "release_task", `{"task_id":"`+a+`"}`)
	if isErr || got["held"] != false {
		t.Fatalf("release: %v %v", isErr, got)
	}
	if held := w.get(t, a)["held"]; held != false {
		t.Errorf("after release: held = %v", held)
	}
	if kind, actor := w.lastEvent(t, a); kind != "task_released" || actor != "mcp:octo" {
		t.Errorf("after release: event %s by %q", kind, actor)
	}
}

func TestTransitionTask(t *testing.T) {
	w := newWriteEnv(t)
	a, b := w.task(t, "a"), w.task(t, "b")

	// The tool and REST make the same move.
	if code := w.restDo(t, "POST", "/tasks/"+b+"/transition", `{"to":"blocked","note":"n"}`, nil); code != 200 {
		t.Fatalf("REST transition: %d", code)
	}
	isErr, got := w.tool(t, "transition_task", `{"task_id":"`+a+`","to":"blocked","note":"n"}`)
	if isErr || got["state"] != "blocked" || got["state"] != w.get(t, b)["state"] {
		t.Fatalf("blocked: %v %v", isErr, got)
	}
	if kind, actor := w.lastEvent(t, a); kind != "transition" || actor != "mcp:octo" {
		t.Errorf("event %s by %q", kind, actor)
	}
	if isErr, got = w.tool(t, "transition_task", `{"task_id":"`+a+`","to":"failed"}`); isErr || got["state"] != "failed" {
		t.Fatalf("failed: %v %v", isErr, got)
	}

	// ready is a permitted target, but not from failed: the REST error comes back.
	var rest map[string]map[string]any
	w.restDo(t, "POST", "/tasks/"+b+"/transition", `{"to":"failed"}`, nil)
	code := w.restDo(t, "POST", "/tasks/"+b+"/transition", `{"to":"ready"}`, &rest)
	isErr, got = w.tool(t, "transition_task", `{"task_id":"`+a+`","to":"ready"}`)
	if !isErr || code != 409 || got["code"] != rest["error"]["code"] || got["message"] != rest["error"]["message"] {
		t.Errorf("ready from failed: tool %v %v, REST %d %v", isErr, got, code, rest)
	}
	if s := w.get(t, a)["state"]; s != "failed" {
		t.Errorf("state = %v", s)
	}
}

func TestTransitionChecksToReview(t *testing.T) {
	w := newWriteEnv(t)
	a := w.inChecks(t)
	isErr, got := w.tool(t, "transition_task", `{"task_id":"`+a+`","to":"review","note":"bypass"}`)
	if isErr || got["state"] != "review" {
		t.Fatalf("checks to review: %v %v", isErr, got)
	}
	if kind, actor := w.lastEvent(t, a); kind != "operator_bypass" || actor != "mcp:octo" {
		t.Errorf("event %s by %q", kind, actor)
	}

	// The bypass created review tasks; the tool refuses them.
	var reviews []map[string]any
	w.restDo(t, "GET", "/projects/"+w.proj+"/tasks?kind=review", "", &reviews)
	if len(reviews) == 0 {
		t.Fatal("no review tasks")
	}
	r := reviews[0]["id"].(string)
	isErr, got = w.tool(t, "transition_task", `{"task_id":"`+r+`","to":"blocked"}`)
	if !isErr || got["code"] != "TASK_KIND_NOT_ALLOWED" {
		t.Errorf("review task: %v %v", isErr, got)
	}
	if s := w.get(t, r)["state"]; s == "blocked" {
		t.Error("review task was transitioned")
	}
}
