package store

import (
	"context"
	"testing"
	"time"
)

func actorFixture(t *testing.T, n int) (Store, []string) {
	t.Helper()
	st, err := Open("file::memory:?cache=shared", defaultTestAllowedModels())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	proj, _ := st.CreateProject(ctx, "p", "https://github.com/example/repo")
	doc, _ := st.CreateDocument(ctx, proj.ID, "design", "D", "D.md", nil)
	inputs := make([]TaskInput, n)
	for i := range inputs {
		inputs[i] = TaskInput{Title: "T", Spec: "s", DocumentID: doc.ID, Model: "haiku"}
	}
	tasks, err := st.CreateTasks(ctx, proj.ID, inputs)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	ids := make([]string, n)
	for i, tk := range tasks {
		ids[i] = tk.ID
	}
	return st, ids
}

func transitionActors(t *testing.T, st Store, id string) []string {
	t.Helper()
	events, err := st.ListEvents(context.Background(), id)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	var actors []string
	for _, e := range events {
		if e.Kind == "transition" {
			actors = append(actors, e.Actor)
		}
	}
	return actors
}

func TestPromoteTaskWithActorRecordsActor(t *testing.T) {
	st, ids := actorFixture(t, 2)
	ctx := context.Background()
	if _, err := st.PromoteTaskWithActor(ctx, ids[0], "mcp:someone"); err != nil {
		t.Fatalf("promote: %v", err)
	}
	if got := transitionActors(t, st, ids[0]); len(got) != 1 || got[0] != "mcp:someone" {
		t.Errorf("actors = %v, want [mcp:someone]", got)
	}
	if _, err := st.PromoteTaskWithActor(ctx, ids[1], ""); err != nil {
		t.Fatalf("promote: %v", err)
	}
	if got := transitionActors(t, st, ids[1]); len(got) != 1 || got[0] != "system" {
		t.Errorf("actors = %v, want [system]", got)
	}
}

func TestTransitionTaskWithActorRecordsActor(t *testing.T) {
	st, ids := actorFixture(t, 3)
	ctx := context.Background()
	if _, err := st.TransitionTaskWithActor(ctx, ids[0], "blocked", "mcp:someone", nil); err != nil {
		t.Fatalf("transition: %v", err)
	}
	if got := transitionActors(t, st, ids[0]); len(got) != 1 || got[0] != "mcp:someone" {
		t.Errorf("actors = %v, want [mcp:someone]", got)
	}
	if _, err := st.TransitionTaskWithActor(ctx, ids[1], "blocked", "", nil); err != nil {
		t.Fatalf("transition: %v", err)
	}
	if got := transitionActors(t, st, ids[1]); len(got) != 1 || got[0] != "system" {
		t.Errorf("actors = %v, want [system]", got)
	}
	if _, err := st.TransitionTask(ctx, ids[2], "blocked", nil); err != nil {
		t.Fatalf("transition: %v", err)
	}
	if got := transitionActors(t, st, ids[2]); len(got) != 1 || got[0] != "system" {
		t.Errorf("actors = %v, want [system]", got)
	}
}

// Only the requested transition's event carries the actor; earlier events keep theirs.
func TestTransitionActorLeavesOtherEventsAlone(t *testing.T) {
	st, ids := actorFixture(t, 1)
	ctx := context.Background()
	id := ids[0]
	if _, err := st.PromoteTask(ctx, id); err != nil {
		t.Fatalf("promote: %v", err)
	}
	if _, err := st.ClaimTask(ctx, id, "agent-1", "haiku", time.Minute); err != nil {
		t.Fatalf("claim: %v", err)
	}
	before, err := st.ListEvents(ctx, id)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if _, err := st.TransitionTaskWithActor(ctx, id, "failed", "mcp:someone", nil); err != nil {
		t.Fatalf("transition: %v", err)
	}
	after, err := st.ListEvents(ctx, id)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(after) != len(before)+1 {
		t.Fatalf("events: before %d, after %d; want exactly one new", len(before), len(after))
	}
	for i, e := range before {
		if after[i].Actor != e.Actor {
			t.Errorf("event %d actor changed from %q to %q", i, e.Actor, after[i].Actor)
		}
	}
	if last := after[len(after)-1]; last.Actor != "mcp:someone" || last.Kind != "transition" {
		t.Errorf("new event = %s by %q, want transition by mcp:someone", last.Kind, last.Actor)
	}
}

// A transition with server-side consequences: only the requested event carries the actor.
func TestTransitionActorLeavesConsequenceEventsAlone(t *testing.T) {
	ctx := context.Background()
	st, projectID, docID := newBranchTestStore(t)
	tasks, err := st.CreateTasks(ctx, projectID, []TaskInput{
		{Title: "Task", Spec: "Spec", DocumentID: docID, Model: "haiku", ReviewModels: []string{"opus"}, AwaitChecks: true},
	})
	if err != nil {
		t.Fatalf("CreateTasks: %v", err)
	}
	id := tasks[0].ID
	if _, err := st.PromoteTask(ctx, id); err != nil {
		t.Fatalf("promote: %v", err)
	}
	if _, err := st.ClaimTask(ctx, id, "worker", "haiku", 5*time.Minute); err != nil {
		t.Fatalf("claim: %v", err)
	}
	sub, err := st.SubmitTask(ctx, id, "worker", "done", nil, []LinkInput{
		{Kind: "pr", Value: "https://github.com/o/r/pull/1"},
	}, 5, nil, nil, testUnlimitedResearchBudget)
	if err != nil || sub.State != "checks" {
		t.Fatalf("submit: state=%v err=%v", sub.State, err)
	}
	before, _ := st.ListEvents(ctx, id)
	if _, err := st.TransitionTaskWithActor(ctx, id, "review", "mcp:someone", nil); err != nil {
		t.Fatalf("transition: %v", err)
	}
	after, err := st.ListEvents(ctx, id)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	var sawTransition, sawSpawn bool
	for _, e := range after[len(before):] {
		switch e.Kind {
		case "spawn_review":
			sawSpawn = true
			if e.Actor != "system" {
				t.Errorf("spawn_review actor = %q, want system", e.Actor)
			}
		default:
			sawTransition = true
			if e.Actor != "mcp:someone" {
				t.Errorf("%s actor = %q, want mcp:someone", e.Kind, e.Actor)
			}
		}
	}
	if !sawTransition || !sawSpawn {
		t.Errorf("requested=%v spawn_review=%v, want both", sawTransition, sawSpawn)
	}
	all, err := st.ListTasks(ctx, projectID, TaskListFilter{})
	if err != nil {
		t.Fatalf("list tasks: %v", err)
	}
	for _, tk := range all {
		if tk.ID == id {
			continue
		}
		evs, _ := st.ListEvents(ctx, tk.ID)
		for _, e := range evs {
			if e.Actor == "mcp:someone" {
				t.Errorf("spawned task %s event %s carries the operator actor", tk.ID, e.Kind)
			}
		}
	}
}
