package mcptools

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestListTasksRequiresState(t *testing.T) {
	var buf bytes.Buffer
	called := false
	a := NewAdapter(map[string]http.HandlerFunc{"GET /projects/{id}/tasks": func(w http.ResponseWriter, r *http.Request) {
		called = true
	}}, slog.New(slog.NewTextHandler(&buf, nil)))
	for _, args := range []string{`{"project_id":"proj-1"}`, `{"project_id":"proj-1","state":""}`} {
		buf.Reset()
		r := callTool(t, a, "list_tasks", args)
		if !r.Result.IsError || r.Result.StructuredContent["code"] != "INVALID_STATE" || called {
			t.Errorf("%s: result %+v called=%v", args, r, called)
		}
		for _, want := range []string{"tool=list_tasks", "project_id=proj-1", "status=400"} {
			if !strings.Contains(buf.String(), want) {
				t.Errorf("%s: audit line missing %q: %s", args, want, buf.String())
			}
		}
	}
}

func TestListTasksAlwaysAsksForSummaries(t *testing.T) {
	var query map[string][]string
	a := NewAdapter(map[string]http.HandlerFunc{"GET /projects/{id}/tasks": func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		w.Write([]byte(`[]`))
	}}, nil)
	r := callTool(t, a, "list_tasks", `{"project_id":"p","state":"ready","kind":"review","include_archived":true}`)
	if r.Result.IsError || r.Result.StructuredContent["has_more"] != false {
		t.Fatalf("result: %+v", r)
	}
	want := map[string]string{"fields": "summary", "state": "ready", "kind": "review", "include_archived": "true", "limit": "51"}
	for k, v := range want {
		if got := query[k]; len(got) != 1 || got[0] != v {
			t.Errorf("query %s = %v, want %s", k, got, v)
		}
	}
	for _, k := range []string{"model", "assignee", "include_superseded"} {
		if _, ok := query[k]; ok {
			t.Errorf("query has %s: %v", k, query)
		}
	}
}

// eventsAdapter serves n events, newest first, honouring limit, each with note.
func eventsAdapter(t *testing.T, n int, note string, findings any) *Adapter {
	return NewAdapter(map[string]http.HandlerFunc{"GET /tasks/{id}/events": func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("order") != "desc" {
			t.Errorf("order = %q", r.URL.Query().Get("order"))
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		out := []map[string]any{}
		for i := n; i > 0 && len(out) < limit; i-- {
			out = append(out, map[string]any{"id": strconv.Itoa(i), "note": note, "findings": findings, "disputes": nil})
		}
		json.NewEncoder(w).Encode(out)
	}}, nil)
}

func events(t *testing.T, r toolResp) []map[string]any {
	t.Helper()
	raw, _ := r.Result.StructuredContent["events"].([]any)
	if raw == nil {
		t.Fatalf("no events: %+v", r.Result.StructuredContent)
	}
	out := make([]map[string]any, len(raw))
	for i, e := range raw {
		out[i] = e.(map[string]any)
	}
	return out
}

func TestEventTextIsCut(t *testing.T) {
	for name, note := range map[string]string{
		"ascii":     strings.Repeat("x", 3000),
		"multibyte": strings.Repeat("é日🙂", 1000),
	} {
		a := eventsAdapter(t, 1, note, nil)
		ev := events(t, callTool(t, a, "get_task_events", `{"task_id":"t"}`))[0]
		got := ev["note"].(string)
		kept, marker, ok := strings.Cut(got, " …[cut:")
		if !ok || !strings.Contains(marker, "2000 of 3000 characters") {
			t.Errorf("%s: no marker: %q", name, got[len(got)-100:])
		}
		if !utf8.ValidString(got) || utf8.RuneCountInString(kept) != 2000 || !strings.HasPrefix(note, kept) {
			t.Errorf("%s: kept %d characters, valid=%v", name, utf8.RuneCountInString(kept), utf8.ValidString(got))
		}
		ev = events(t, callTool(t, a, "get_task_events", `{"task_id":"t","full":true}`))[0]
		if ev["note"] != note {
			t.Errorf("%s: full note is %d bytes, want %d", name, len(ev["note"].(string)), len(note))
		}
	}
	// At the limit nothing is cut.
	note := strings.Repeat("é", 2000)
	if got := events(t, callTool(t, eventsAdapter(t, 1, note, nil), "get_task_events", `{"task_id":"t"}`))[0]["note"]; got != note {
		t.Errorf("2000-character note was changed")
	}
}

func TestEventFindingsAreCut(t *testing.T) {
	short := []any{map[string]any{"id": "f1", "summary": "<ok>"}}
	ev := events(t, callTool(t, eventsAdapter(t, 1, "n", short), "get_task_events", `{"task_id":"t"}`))[0]
	if _, ok := ev["findings"].([]any); !ok {
		t.Errorf("short findings changed: %v", ev["findings"])
	}
	long := []any{map[string]any{"id": "f1", "summary": strings.Repeat("ü", 3000)}}
	a := eventsAdapter(t, 1, "n", long)
	ev = events(t, callTool(t, a, "get_task_events", `{"task_id":"t"}`))[0]
	s, ok := ev["findings"].(string)
	if !ok || !utf8.ValidString(s) || !strings.HasPrefix(s, `[{"id":"f1","summary":"üü`) || !strings.Contains(s, " …[cut: 2000 of ") {
		t.Errorf("findings not cut: %.120v", ev["findings"])
	}
	ev = events(t, callTool(t, a, "get_task_events", `{"task_id":"t","full":true}`))[0]
	if f, ok := ev["findings"].([]any); !ok || len(f) != 1 {
		t.Errorf("full findings: %.120v", ev["findings"])
	}
}

func TestEventsHasMore(t *testing.T) {
	a := eventsAdapter(t, 5, "n", nil)
	for limit, want := range map[int]bool{4: true, 5: false, 6: false} {
		r := callTool(t, a, "get_task_events", `{"task_id":"t","limit":`+strconv.Itoa(limit)+`}`)
		evs := events(t, r)
		if r.Result.StructuredContent["has_more"] != want || len(evs) != min(limit, 5) || evs[0]["id"] != "5" {
			t.Errorf("limit %d: %v", limit, r.Result.StructuredContent)
		}
	}
	if r := callTool(t, a, "get_task_events", `{"task_id":"t","limit":201}`); !r.Result.IsError || r.Result.StructuredContent["code"] != "INVALID_LIMIT" {
		t.Errorf("limit 201: %+v", r)
	}
}

// The REST body is far over the result cap, but once each event is cut the page fits: the raw
// size must not stop the cutting.
func TestEventsCutWhateverTheRawSize(t *testing.T) {
	a := eventsAdapter(t, 60, strings.Repeat("y", 170000), nil)
	r := callTool(t, a, "get_task_events", `{"task_id":"t"}`)
	sc := r.Result.StructuredContent
	evs := events(t, r)
	if r.Result.IsError || sc["truncated"] != nil || sc["has_more"] != true || len(evs) != 50 {
		t.Fatalf("result: error=%v truncated=%v has_more=%v events=%d", r.Result.IsError, sc["truncated"], sc["has_more"], len(evs))
	}
	for _, ev := range evs {
		if n := utf8.RuneCountInString(ev["note"].(string)); n > 2100 {
			t.Fatalf("note of %d characters", n)
		}
	}
	// With full the result is over the cap and is marked truncated instead.
	r = callTool(t, a, "get_task_events", `{"task_id":"t","full":true}`)
	if r.Result.StructuredContent["truncated"] != true {
		t.Errorf("full result not truncated")
	}
}
