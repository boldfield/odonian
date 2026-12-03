package mcptools

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

// transitionAdapter serves GET /tasks/{id} with task and counts calls to the transition handler,
// recording the id and body it was called with.
func transitionAdapter(task map[string]any, logger *slog.Logger) (*Adapter, *int, *map[string]any) {
	calls := 0
	var got map[string]any
	a := NewAdapter(map[string]http.HandlerFunc{
		"GET /tasks/{id}": func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(task)
		},
		"POST /tasks/{id}/transition": func(w http.ResponseWriter, r *http.Request) {
			calls++
			json.NewDecoder(r.Body).Decode(&got)
			got["id"] = r.PathValue("id")
			w.Write([]byte(`{"state":"` + got["to"].(string) + `"}`))
		},
	}, logger)
	return a, &calls, &got
}

func TestTransitionRefusesTargets(t *testing.T) {
	a, calls, _ := transitionAdapter(map[string]any{"id": "t1", "kind": "implement", "state": "review"}, nil)
	for _, to := range []string{"done", "approved", "in_progress", "superseded", "abandoned", "review", ""} {
		r := callTool(t, a, "transition_task", `{"task_id":"t1","to":"`+to+`"}`)
		if !r.Result.IsError || r.Result.StructuredContent["code"] != "TARGET_NOT_ALLOWED" {
			t.Errorf("to %q: %+v", to, r)
		}
	}
	if *calls != 0 {
		t.Errorf("transition handler called %d times", *calls)
	}
}

func TestTransitionRefusesReviewAndMergeTasks(t *testing.T) {
	for _, kind := range []string{"review", "merge", ""} {
		a, calls, _ := transitionAdapter(map[string]any{"id": "t1", "kind": kind, "state": "ready", "target_task_id": "p"}, nil)
		for _, to := range []string{"ready", "blocked", "failed"} {
			r := callTool(t, a, "transition_task", `{"task_id":"t1","to":"`+to+`"}`)
			if !r.Result.IsError || r.Result.StructuredContent["code"] != "TASK_KIND_NOT_ALLOWED" {
				t.Errorf("kind %q to %s: %+v", kind, to, r)
			}
		}
		if *calls != 0 {
			t.Errorf("kind %q: transition handler called %d times", kind, *calls)
		}
	}
}

func TestTransitionPassesToREST(t *testing.T) {
	var buf bytes.Buffer
	// A task larger than a tool result is still read whole, so it is transitioned.
	task := map[string]any{"id": "t1-full", "kind": "implement", "state": "checks", "spec": strings.Repeat("x", 300*1024)}
	a, calls, got := transitionAdapter(task, slog.New(slog.NewTextHandler(&buf, nil)))
	r := callTool(t, a, "transition_task", `{"task_id":"t1","to":"review","note":"why","actor":"root"}`)
	if !r.Result.IsError {
		t.Errorf("actor accepted as input: %+v", r)
	}
	r = callTool(t, a, "transition_task", `{"task_id":"t1","to":"review","note":"why"}`)
	if r.Result.IsError || r.Result.StructuredContent["state"] != "review" || *calls != 1 {
		t.Fatalf("result %+v, calls %d", r, *calls)
	}
	// The handler transitions the task that was read, with the actor from the token.
	if (*got)["id"] != "t1-full" || (*got)["to"] != "review" || (*got)["note"] != "why" || (*got)["actor"] != "mcp:octo" {
		t.Errorf("body = %v", *got)
	}
	if n := strings.Count(buf.String(), "tool=transition_task"); n != 1 || strings.Contains(buf.String(), "read_task") {
		t.Errorf("audit: %s", buf.String())
	}
}

func TestTransitionReadErrorIsToolError(t *testing.T) {
	calls := 0
	a := NewAdapter(map[string]http.HandlerFunc{
		"GET /tasks/{id}": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(404)
			w.Write([]byte(`{"error":{"code":"NOT_FOUND","message":"Task not found"}}`))
		},
		"POST /tasks/{id}/transition": func(http.ResponseWriter, *http.Request) { calls++ },
	}, nil)
	r := callTool(t, a, "transition_task", `{"task_id":"nope","to":"blocked"}`)
	if !r.Result.IsError || r.Result.StructuredContent["code"] != "NOT_FOUND" || calls != 0 {
		t.Errorf("result %+v, calls %d", r, calls)
	}
}

func TestTransitionHasOneDeadline(t *testing.T) {
	a := NewAdapter(map[string]http.HandlerFunc{
		"GET /tasks/{id}": func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(40 * time.Millisecond)
			w.Write([]byte(`{"id":"t1","kind":"implement","state":"ready"}`))
		},
		"POST /tasks/{id}/transition": func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(40 * time.Millisecond)
			w.Write([]byte(`{"state":"blocked"}`))
		},
	}, nil)
	a.timeout = 50 * time.Millisecond
	// Each call finishes within 50ms, but the two together do not: the read and the transition
	// share one deadline, not one each.
	r := callTool(t, a, "transition_task", `{"task_id":"t1","to":"blocked"}`)
	if !r.Result.IsError || r.Result.StructuredContent["code"] != "TIMEOUT" {
		t.Errorf("result: %+v", r)
	}
}
