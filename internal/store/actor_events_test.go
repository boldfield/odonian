package store

import (
	"strings"
	"testing"
)

// actorEvents returns the actor of every event of the given kind on the fixture task.
func (f *reviewModelsFixture) actorEvents(t *testing.T, kind string) []Event {
	t.Helper()
	events, err := f.store.ListEvents(f.ctx, f.task)
	if err != nil {
		t.Fatal(err)
	}
	var out []Event
	for _, e := range events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func (f *reviewModelsFixture) otherTask(t *testing.T) string {
	t.Helper()
	tasks, err := f.store.CreateTasks(f.ctx, f.proj, []TaskInput{{
		Title: "Other", Spec: "Other work", DocumentID: f.get(t).DocumentID, Model: "haiku", ReviewModels: []string{"opus"},
	}})
	if err != nil {
		t.Fatalf("create other task: %v", err)
	}
	return tasks[0].ID
}

func TestOperatorUpdatesRecordActor(t *testing.T) {
	for _, tc := range []struct{ name, actor, want string }{
		{"supplied", "mcp:alice", "mcp:alice"},
		{"default", "", "system"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReviewModelsFixture(t, []string{"opus"})
			other := f.otherTask(t)

			if _, err := f.store.UpdateTaskDependsOn(f.ctx, f.task, []string{other}, nil, nil, tc.actor); err != nil {
				t.Fatal(err)
			}
			evs := f.actorEvents(t, "task_updated")
			if len(evs) != 1 || evs[0].Actor != tc.want || !strings.Contains(*evs[0].Note, "depends_on") {
				t.Fatalf("dependency update events = %+v, want one by %q", evs, tc.want)
			}

			if _, err := f.store.UpdateTaskAwaitChecks(f.ctx, f.task, true, tc.actor); err != nil {
				t.Fatal(err)
			}
			evs = f.actorEvents(t, "task_updated")
			if len(evs) != 2 || evs[1].Actor != tc.want || !strings.Contains(*evs[1].Note, "await_checks false -> true") {
				t.Fatalf("await_checks update events = %+v, want second by %q", evs, tc.want)
			}

			if _, err := f.store.HoldTask(f.ctx, f.task, tc.actor); err != nil {
				t.Fatal(err)
			}
			evs = f.actorEvents(t, "task_held")
			if len(evs) != 1 || evs[0].Actor != tc.want {
				t.Fatalf("hold events = %+v, want one by %q", evs, tc.want)
			}

			if _, err := f.store.ReleaseTask(f.ctx, f.task, tc.actor, 5, nil, nil, testUnlimitedResearchBudget); err != nil {
				t.Fatal(err)
			}
			evs = f.actorEvents(t, "task_released")
			if len(evs) != 1 || evs[0].Actor != tc.want {
				t.Fatalf("release events = %+v, want one by %q", evs, tc.want)
			}
		})
	}
}

func TestReviewModelsAndDepsUpdateRecordsActorForBoth(t *testing.T) {
	f := newReviewModelsFixture(t, []string{"opus"})
	other := f.otherTask(t)
	awaitChecks := true

	if _, err := f.store.UpdateTaskReviewModelsAndDeps(f.ctx, f.task, []string{"sonnet"}, []string{other}, "mcp:bob", 5, nil, nil, testUnlimitedResearchBudget, &awaitChecks, nil); err != nil {
		t.Fatal(err)
	}
	models := f.actorEvents(t, "review_models_changed")
	if len(models) != 1 || models[0].Actor != "mcp:bob" {
		t.Fatalf("review_models_changed events = %+v", models)
	}
	updated := f.actorEvents(t, "task_updated")
	if len(updated) != 1 || updated[0].Actor != "mcp:bob" ||
		!strings.Contains(*updated[0].Note, "depends_on") || !strings.Contains(*updated[0].Note, "await_checks") {
		t.Fatalf("task_updated events = %+v, want one by mcp:bob covering deps and await_checks", updated)
	}
}
