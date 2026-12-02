package store

import (
	"context"
	"fmt"
	"testing"
)

func TestListProjectsLimit(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	ctx := context.Background()
	for i := 0; i < 4; i++ {
		if _, err := s.CreateProject(ctx, fmt.Sprintf("limit-proj-%d", i), "https://example.com/r"); err != nil {
			t.Fatalf("CreateProject: %v", err)
		}
	}
	all, err := s.ListProjects(ctx, ProjectListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.ListProjects(ctx, ProjectListFilter{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != all[0].ID || got[1].ID != all[1].ID {
		t.Fatalf("limit 2 = %v, want first two of %d rows", got, len(all))
	}
}

func TestListDocumentsLimit(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	ctx := context.Background()
	p, err := s.CreateProject(ctx, "limit-docs", "https://example.com/r")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if _, err := s.CreateDocument(ctx, p.ID, "feature_spec", fmt.Sprintf("f%d", i), fmt.Sprintf("docs/f%d.md", i), nil); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.ListDocuments(ctx, p.ID, nil)
	if err != nil || len(all) != 4 {
		t.Fatalf("ListDocuments = %d, %v", len(all), err)
	}
	got, err := s.ListDocumentsLimit(ctx, p.ID, nil, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("limit 3 returned %d", len(got))
	}
	for i := range got {
		if got[i].ID != all[i].ID {
			t.Errorf("row %d = %s, want %s", i, got[i].ID, all[i].ID)
		}
	}
}

func TestListEventsLimitOrdering(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	ctx := context.Background()
	p, err := s.CreateProject(ctx, "limit-events", "https://example.com/r")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := s.CreateDocument(ctx, p.ID, "design", "d", "DESIGN.md", nil)
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := s.CreateTasks(ctx, p.ID, []TaskInput{{Title: "t", Spec: "s", DocumentID: doc.ID}})
	if err != nil {
		t.Fatal(err)
	}
	taskID := tasks[0].ID

	// Five more events, every pair sharing one timestamp, so id breaks the ties.
	stamps := []string{"2030-01-01T00:00:00.000000000Z", "2030-01-01T00:00:00.000000000Z", "2030-01-02T00:00:00.000000000Z", "2030-01-02T00:00:00.000000000Z", "2030-01-02T00:00:00.000000000Z"}
	for i, ts := range stamps {
		if _, err := s.Conn().ExecContext(ctx,
			`INSERT INTO event (id, task_id, actor, kind, created_at) VALUES (?, ?, 'tester', 'note', ?)`,
			fmt.Sprintf("zz-ev-%d", i), taskID, ts); err != nil {
			t.Fatal(err)
		}
	}

	asc, err := s.ListEvents(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(asc) < 5 {
		t.Fatalf("expected at least 5 events, got %d", len(asc))
	}
	desc, err := s.ListEventsLimit(ctx, taskID, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(desc) != len(asc) {
		t.Fatalf("desc len %d != asc len %d", len(desc), len(asc))
	}
	for i := range asc {
		if desc[len(desc)-1-i].ID != asc[i].ID {
			t.Fatalf("desc is not the reverse of asc at %d", i)
		}
	}

	top, err := s.ListEventsLimit(ctx, taskID, true, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(top) != 3 {
		t.Fatalf("limited desc len = %d", len(top))
	}
	for i := range top {
		if top[i].ID != desc[i].ID {
			t.Errorf("desc[%d] = %s, want %s", i, top[i].ID, desc[i].ID)
		}
	}
	// Same-timestamp events come back in id order, in both directions.
	if top[0].ID != "zz-ev-4" || top[1].ID != "zz-ev-3" || top[2].ID != "zz-ev-2" {
		t.Errorf("unstable newest-first tie order: %s %s %s", top[0].ID, top[1].ID, top[2].ID)
	}

	first, err := s.ListEventsLimit(ctx, taskID, false, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 || first[0].ID != asc[0].ID || first[1].ID != asc[1].ID {
		t.Errorf("limited asc is not the first rows of ListEvents")
	}
}
