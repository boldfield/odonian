package store

import (
	"errors"
	"strings"
	"testing"
)

func (f *reviewModelsFixture) setState(t *testing.T, id, state string) {
	t.Helper()
	if _, err := f.store.Conn().ExecContext(f.ctx, `UPDATE task SET state = ? WHERE id = ?`, state, id); err != nil {
		t.Fatalf("set state %s: %v", state, err)
	}
}

func (f *reviewModelsFixture) setAgentMerge(t *testing.T, v bool) {
	t.Helper()
	if _, err := f.store.Conn().ExecContext(f.ctx, `UPDATE task SET agent_merge = ? WHERE id = ?`, v, f.task); err != nil {
		t.Fatalf("set agent_merge: %v", err)
	}
}

func errCode(err error) string {
	var v *ValidationError
	if errors.As(err, &v) {
		return v.Code
	}
	return conflictCode(err)
}

func TestUpdateTaskAgentMergeAcceptedStates(t *testing.T) {
	for _, state := range []string{"backlog", "ready", "in_progress", "checks", "review", "blocked"} {
		t.Run(state, func(t *testing.T) {
			f := newReviewModelsFixture(t, []string{"opus"})
			f.setState(t, f.task, state)
			got, err := f.store.UpdateTaskAgentMerge(f.ctx, f.task, true, nil, "tester")
			if err != nil {
				t.Fatalf("update: %v", err)
			}
			if !got.AgentMerge || got.State != state {
				t.Errorf("agent_merge = %t, state = %s", got.AgentMerge, got.State)
			}
			if !f.get(t).AgentMerge {
				t.Errorf("stored agent_merge not changed")
			}
		})
	}
}

func TestUpdateTaskAgentMergeRefusedStates(t *testing.T) {
	for _, state := range []string{"approved", "done", "failed", "superseded", "abandoned"} {
		for _, v := range []bool{false, true} {
			f := newReviewModelsFixture(t, []string{"opus"})
			f.setState(t, f.task, state)
			_, err := f.store.UpdateTaskAgentMerge(f.ctx, f.task, v, nil, "tester")
			if errCode(err) != "CONFLICT" || !strings.Contains(err.Error(), "merge decision") {
				t.Errorf("%s (value %t): err = %v, want CONFLICT about the merge decision", state, v, err)
			}
			if f.get(t).AgentMerge {
				t.Errorf("%s: refused update changed agent_merge", state)
			}
		}
	}
}

func TestUpdateTaskAgentMergeRefusedOnReviewAndMergeKinds(t *testing.T) {
	f := newReviewModelsFixture(t, []string{"opus"})
	f.toReview(t)
	child := f.children(t, 1)[0]
	if _, err := f.store.UpdateTaskAgentMerge(f.ctx, child.ID, true, nil, "tester"); errCode(err) != "FIELD_NOT_UPDATABLE" {
		t.Errorf("review task: err = %v", err)
	}
	if _, err := f.store.Conn().ExecContext(f.ctx, `UPDATE task SET kind = 'merge' WHERE id = ?`, child.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.UpdateTaskDependsOn(f.ctx, child.ID, []string{}, nil, boolPtr(true), "tester"); errCode(err) != "FIELD_NOT_UPDATABLE" {
		t.Errorf("merge task: err = %v", err)
	}
}

func TestUpdateTaskAgentMergeEvents(t *testing.T) {
	f := newReviewModelsFixture(t, []string{"opus"})
	if _, err := f.store.UpdateTaskAgentMerge(f.ctx, f.task, false, nil, "mcp:alice"); err != nil {
		t.Fatal(err)
	}
	if evs := f.actorEvents(t, "task_updated"); len(evs) != 0 {
		t.Fatalf("same-value update wrote events: %+v", evs)
	}
	const stale = "2000-01-01T00:00:00Z"
	if _, err := f.store.Conn().ExecContext(f.ctx, `UPDATE task SET updated_at = ? WHERE id = ?`, stale, f.task); err != nil {
		t.Fatal(err)
	}
	got, err := f.store.UpdateTaskAgentMerge(f.ctx, f.task, true, nil, "mcp:alice")
	if err != nil {
		t.Fatal(err)
	}
	if !got.AgentMerge || got.UpdatedAt == stale || f.get(t).UpdatedAt == stale {
		t.Errorf("agent_merge = %t, updated_at = %s: want true and a bumped updated_at", got.AgentMerge, got.UpdatedAt)
	}
	evs := f.actorEvents(t, "task_updated")
	if len(evs) != 1 || evs[0].Actor != "mcp:alice" || !strings.Contains(*evs[0].Note, "agent_merge false -> true") {
		t.Fatalf("task_updated events = %+v, want one by mcp:alice with agent_merge false -> true", evs)
	}
}

func TestUpdateTaskAgentMergeCombinedIsAtomic(t *testing.T) {
	f := newReviewModelsFixture(t, []string{"opus"})
	other := f.otherTask(t)
	if _, err := f.store.UpdateTaskReviewModelsAndDeps(f.ctx, f.task, []string{"nope"}, []string{other}, "t", 5, nil, nil, testUnlimitedResearchBudget, nil, boolPtr(true)); errCode(err) != "UNKNOWN_MODEL" {
		t.Fatalf("err = %v, want UNKNOWN_MODEL", err)
	}
	got := f.get(t)
	if got.AgentMerge || len(got.DependsOn) != 0 {
		t.Errorf("refused update changed agent_merge=%t depends_on=%v", got.AgentMerge, got.DependsOn)
	}

	// A refused agent_merge leaves the other fields unchanged too.
	f.setState(t, f.task, "approved")
	if _, err := f.store.UpdateTaskDependsOn(f.ctx, f.task, []string{other}, boolPtr(true), boolPtr(true), "t"); errCode(err) != "CONFLICT" {
		t.Fatalf("err = %v, want CONFLICT", err)
	}
	got = f.get(t)
	if got.AgentMerge || got.AwaitChecks || len(got.DependsOn) != 0 {
		t.Errorf("refused update changed agent_merge=%t await_checks=%t depends_on=%v", got.AgentMerge, got.AwaitChecks, got.DependsOn)
	}

	// Accepted together: one event naming both changes.
	f.setState(t, f.task, "ready")
	if _, err := f.store.UpdateTaskReviewModelsAndDeps(f.ctx, f.task, []string{"sonnet"}, []string{other}, "t", 5, nil, nil, testUnlimitedResearchBudget, nil, boolPtr(true)); err != nil {
		t.Fatal(err)
	}
	got = f.get(t)
	if !got.AgentMerge || len(got.DependsOn) != 1 {
		t.Errorf("combined update: agent_merge=%t depends_on=%v", got.AgentMerge, got.DependsOn)
	}
	evs := f.actorEvents(t, "task_updated")
	if len(evs) != 1 || !strings.Contains(*evs[0].Note, "depends_on") || !strings.Contains(*evs[0].Note, "agent_merge false -> true") {
		t.Errorf("task_updated events = %+v", evs)
	}
}

func TestUpdateTaskAgentMergeContinuationParent(t *testing.T) {
	f := newReviewModelsFixture(t, []string{"opus"})
	tasks, err := f.store.CreateTasks(f.ctx, f.proj, []TaskInput{{
		Title: "Research", Spec: "Investigate\n\n## Continuation manifest\nPropose follow-ups.", DocumentID: f.get(t).DocumentID,
		Model: "haiku", ReviewModels: []string{"opus"}, Track: "research", AgentMerge: false,
	}})
	if err != nil {
		t.Fatalf("create research task: %v", err)
	}
	id := tasks[0].ID
	if _, err := f.store.UpdateTaskAgentMerge(f.ctx, id, true, nil, "t"); errCode(err) != "AGENT_MERGE_CONTINUATION_PARENT" {
		t.Fatalf("set true: err = %v", err)
	}
	if _, err := f.store.Conn().ExecContext(f.ctx, `UPDATE task SET agent_merge = 1 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	got, err := f.store.UpdateTaskAgentMerge(f.ctx, id, false, nil, "t")
	if err != nil || got.AgentMerge {
		t.Fatalf("set false: agent_merge=%t err=%v", got.AgentMerge, err)
	}
}

func (f *reviewModelsFixture) mergeTasks(t *testing.T) []Task {
	t.Helper()
	all, err := f.store.ListTasks(f.ctx, f.proj, TaskListFilter{})
	if err != nil {
		t.Fatalf("list tasks: %v", err)
	}
	var out []Task
	for _, tk := range all {
		if tk.Kind == "merge" && tk.TargetTaskID != nil && *tk.TargetTaskID == f.task {
			out = append(out, tk)
		}
	}
	return out
}

func TestUpdateTaskAgentMergeInReviewDrivesAggregation(t *testing.T) {
	t.Run("false to true spawns a merge task", func(t *testing.T) {
		f := newReviewModelsFixture(t, []string{"opus"})
		f.toReview(t)
		if _, err := f.store.UpdateTaskAgentMerge(f.ctx, f.task, true, nil, "t"); err != nil {
			t.Fatal(err)
		}
		if err := f.review(t, f.childIn(t, 1, "opus", "ready"), "approve"); err != nil {
			t.Fatal(err)
		}
		if st := f.get(t).State; st != "approved" {
			t.Errorf("parent state = %s, want approved", st)
		}
		if n := len(f.mergeTasks(t)); n != 1 {
			t.Errorf("merge tasks = %d, want 1", n)
		}
	})
	t.Run("true to false waits for the human", func(t *testing.T) {
		f := newReviewModelsFixture(t, []string{"opus"})
		f.setAgentMerge(t, true)
		f.toReview(t)
		if _, err := f.store.UpdateTaskAgentMerge(f.ctx, f.task, false, nil, "t"); err != nil {
			t.Fatal(err)
		}
		if err := f.review(t, f.childIn(t, 1, "opus", "ready"), "approve"); err != nil {
			t.Fatal(err)
		}
		if st := f.get(t).State; st != "approved" {
			t.Errorf("parent state = %s, want approved", st)
		}
		if n := len(f.mergeTasks(t)); n != 0 {
			t.Errorf("merge tasks = %d, want 0", n)
		}
	})
}

func boolPtr(v bool) *bool { return &v }
