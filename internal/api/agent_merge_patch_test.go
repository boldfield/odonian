package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/boldfield/odonian/internal/store"
)

// createAgentMergeTask creates one implement task through the API and returns its id.
func createAgentMergeTask(t *testing.T, server *Server, authHeader, body string) string {
	t.Helper()
	projectID, docID := setupProjectAndDocument(t, server, authHeader)
	body = strings.ReplaceAll(body, "DOC_ID", docID)
	req := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader([]byte(body)))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)
	var tasks []store.Task
	if err := json.NewDecoder(w.Body).Decode(&tasks); err != nil || len(tasks) != 1 {
		t.Fatalf("create task: %d %s", w.Code, w.Body.String())
	}
	return tasks[0].ID
}

func setTaskColumn(t *testing.T, server *Server, taskID, column string, value interface{}) {
	t.Helper()
	if _, err := server.store.Conn().Exec(`UPDATE task SET `+column+` = ? WHERE id = ?`, value, taskID); err != nil {
		t.Fatalf("set %s: %v", column, err)
	}
}

func storedAgentMerge(t *testing.T, server *Server, taskID string) bool {
	t.Helper()
	tk, err := server.store.GetTask(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	return tk.AgentMerge
}

func taskUpdatedEvents(t *testing.T, server *Server, taskID string) []store.Event {
	t.Helper()
	events, err := server.store.ListEvents(context.Background(), taskID)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	var out []store.Event
	for _, e := range events {
		if e.Kind == "task_updated" {
			out = append(out, e)
		}
	}
	return out
}

const buildTaskBody = `[{"title": "Work", "spec": "Do it", "document_id": "DOC_ID", "model": "haiku"}]`

func TestPatchTaskAgentMergeStates(t *testing.T) {
	authHeader := "Bearer test-token"
	for _, state := range []string{"backlog", "ready", "in_progress", "checks", "review", "blocked"} {
		t.Run(state, func(t *testing.T) {
			server := setupTestServer(t, "test-token")
			taskID := createAgentMergeTask(t, server, authHeader, buildTaskBody)
			setTaskColumn(t, server, taskID, "state", state)
			w := patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{"agent_merge": true, "actor": "mcp:alice"})
			if w.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
			}
			var got store.Task
			if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if !got.AgentMerge || got.State != state {
				t.Errorf("response agent_merge = %t, state = %s", got.AgentMerge, got.State)
			}
			evs := taskUpdatedEvents(t, server, taskID)
			if len(evs) != 1 || evs[0].Actor != "mcp:alice" || !strings.Contains(*evs[0].Note, "agent_merge false -> true") {
				t.Errorf("task_updated events = %+v", evs)
			}
		})
	}
	for _, state := range []string{"approved", "done", "failed", "superseded", "abandoned"} {
		t.Run(state, func(t *testing.T) {
			server := setupTestServer(t, "test-token")
			taskID := createAgentMergeTask(t, server, authHeader, buildTaskBody)
			setTaskColumn(t, server, taskID, "state", state)
			for _, v := range []bool{false, true} {
				w := patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{"agent_merge": v})
				if w.Code != http.StatusConflict || errorCode(t, w) != "CONFLICT" || !strings.Contains(w.Body.String(), "merge decision") {
					t.Errorf("value %t: expected 409 CONFLICT about the merge decision, got %d: %s", v, w.Code, w.Body.String())
				}
			}
			if storedAgentMerge(t, server, taskID) {
				t.Errorf("refused PATCH changed agent_merge")
			}
		})
	}
}

func TestPatchTaskAgentMergeKinds(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	taskID := setupTaskInReview(t, server, authHeader)
	var child string
	for _, tk := range mustListTasks(t, server, authHeader, taskID) {
		if tk.Kind == "review" {
			child = tk.ID
		}
	}
	if child == "" {
		t.Fatal("no review child")
	}
	w := patchReviewModels(t, server, authHeader, child, map[string]interface{}{"agent_merge": true})
	if w.Code != http.StatusBadRequest || errorCode(t, w) != "FIELD_NOT_UPDATABLE" {
		t.Errorf("review task: expected 400 FIELD_NOT_UPDATABLE, got %d: %s", w.Code, w.Body.String())
	}
	setTaskColumn(t, server, child, "kind", "merge")
	w = patchReviewModels(t, server, authHeader, child, map[string]interface{}{"agent_merge": true})
	if w.Code != http.StatusBadRequest || errorCode(t, w) != "FIELD_NOT_UPDATABLE" {
		t.Errorf("merge task: expected 400 FIELD_NOT_UPDATABLE, got %d: %s", w.Code, w.Body.String())
	}
}

func TestPatchTaskAgentMergeInvalidValues(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	taskID := createAgentMergeTask(t, server, authHeader, buildTaskBody)
	for name, body := range map[string]string{"null": `{"agent_merge": null}`, "string": `{"agent_merge": "true"}`} {
		req := httptest.NewRequest("PATCH", "/tasks/"+taskID, bytes.NewReader([]byte(body)))
		req.Header.Set("Authorization", authHeader)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		server.mux.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest || errorCode(t, w) != "INVALID_AGENT_MERGE" {
			t.Errorf("%s: expected 400 INVALID_AGENT_MERGE, got %d: %s", name, w.Code, w.Body.String())
		}
	}
	if storedAgentMerge(t, server, taskID) {
		t.Errorf("refused PATCH changed agent_merge")
	}

	w := patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{"spec": "x"})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "agent_merge are updatable") {
		t.Errorf("FIELD_NOT_UPDATABLE message should list agent_merge: %d %s", w.Code, w.Body.String())
	}
}

func TestPatchTaskAgentMergeSameValueIsNoop(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	taskID := createAgentMergeTask(t, server, authHeader, buildTaskBody)
	w := patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{"agent_merge": false})
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if evs := taskUpdatedEvents(t, server, taskID); len(evs) != 0 {
		t.Errorf("same-value PATCH wrote events: %+v", evs)
	}
}

func TestPatchTaskAgentMergeCombinedIsAtomic(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	taskID := createAgentMergeTask(t, server, authHeader, buildTaskBody)
	w := patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{"agent_merge": true, "review_models": []string{"nope"}, "await_checks": true})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
	tk, err := server.store.GetTask(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	if tk.AgentMerge || tk.AwaitChecks {
		t.Errorf("refused PATCH changed agent_merge=%t await_checks=%t", tk.AgentMerge, tk.AwaitChecks)
	}

	w = patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{"agent_merge": true, "await_checks": true})
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var got store.Task
	json.NewDecoder(w.Body).Decode(&got)
	if !got.AgentMerge || !got.AwaitChecks {
		t.Errorf("combined PATCH: agent_merge=%t await_checks=%t", got.AgentMerge, got.AwaitChecks)
	}
}

func TestPatchTaskAgentMergeContinuationParent(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	taskID := createAgentMergeTask(t, server, authHeader,
		`[{"title": "Research", "spec": "Investigate\n\n## Continuation manifest\n", "document_id": "DOC_ID", "model": "haiku", "track": "research"}]`)
	w := patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{"agent_merge": true})
	if w.Code != http.StatusBadRequest || errorCode(t, w) != "AGENT_MERGE_CONTINUATION_PARENT" {
		t.Fatalf("expected 400 AGENT_MERGE_CONTINUATION_PARENT, got %d: %s", w.Code, w.Body.String())
	}
	setTaskColumn(t, server, taskID, "agent_merge", true)
	w = patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{"agent_merge": false})
	if w.Code != http.StatusOK || storedAgentMerge(t, server, taskID) {
		t.Fatalf("expected 200 and agent_merge false, got %d: %s", w.Code, w.Body.String())
	}
}
