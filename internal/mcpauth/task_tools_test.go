package mcpauth

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTaskReadToolsMatchREST(t *testing.T) {
	w := newWriteEnv(t)
	a, b := w.task(t, "a"), w.task(t, "b")
	w.task(t, "c")
	for _, id := range []string{a, b} {
		if code := w.restDo(t, "POST", "/tasks/"+id+"/promote", `{}`, nil); code != 200 {
			t.Fatalf("promote %s: %d", id, code)
		}
	}
	restList := func(path string) []any {
		var rows []any
		w.restDo(t, "GET", path, "", &rows)
		return rows
	}

	// list_tasks returns the REST summaries, which carry no spec.
	base := "/projects/" + w.proj + "/tasks?state=ready&fields=summary"
	isErr, got := w.tool(t, "list_tasks", `{"project_id":"`+w.proj+`","state":"ready"}`)
	if isErr || !reflect.DeepEqual(got["tasks"], any(restList(base))) || got["has_more"] != false {
		t.Errorf("list_tasks = %v %v", isErr, got)
	}
	if rows, _ := got["tasks"].([]any); len(rows) != 2 {
		t.Errorf("list_tasks rows = %v", got["tasks"])
	}
	for _, row := range got["tasks"].([]any) {
		if _, ok := row.(map[string]any)["spec"]; ok {
			t.Errorf("summary has a spec: %v", row)
		}
	}
	isErr, got = w.tool(t, "list_tasks", `{"project_id":"`+w.proj+`","state":"ready","limit":1}`)
	if isErr || !reflect.DeepEqual(got["tasks"], any(restList(base+"&limit=1"))) || got["has_more"] != true {
		t.Errorf("list_tasks limit 1 = %v %v", isErr, got)
	}
	if isErr, got = w.tool(t, "list_tasks", `{"project_id":"`+w.proj+`"}`); !isErr || got["code"] != "INVALID_STATE" {
		t.Errorf("list_tasks without state = %v %v", isErr, got)
	}

	// get_task returns the REST task, spec included.
	isErr, got = w.tool(t, "get_task", `{"task_id":"`+a+`"}`)
	if rest := w.get(t, a); isErr || !reflect.DeepEqual(got, rest) || got["spec"] != "s" {
		t.Errorf("get_task = %v %v, REST %v", isErr, got, rest)
	}
	var restErr map[string]map[string]any
	w.restDo(t, "GET", "/tasks/nope", "", &restErr)
	if isErr, got = w.tool(t, "get_task", `{"task_id":"nope"}`); !isErr || got["code"] != restErr["error"]["code"] {
		t.Errorf("get_task unknown = %v %v, REST %v", isErr, got, restErr)
	}

	// Events: a run of transitions, one with a long multi-byte note.
	long := strings.Repeat("日本", 1500)
	for i := 0; i < 4; i++ {
		to, note := "blocked", "note "+strconv.Itoa(i)
		if i%2 == 1 {
			to = "ready"
		}
		if i == 2 {
			note = long
		}
		body, _ := json.Marshal(map[string]string{"to": to, "note": note})
		if code := w.restDo(t, "POST", "/tasks/"+a+"/transition", string(body), nil); code != 200 {
			t.Fatalf("transition %d: %d", i, code)
		}
	}
	all := restList("/tasks/" + a + "/events")
	n := len(all)
	if n < 5 {
		t.Fatalf("only %d events", n)
	}
	newest := make([]any, n)
	for i, ev := range all {
		newest[n-1-i] = ev
	}
	isErr, got = w.tool(t, "get_task_events", `{"task_id":"`+a+`","full":true}`)
	if isErr || !reflect.DeepEqual(got["events"], any(newest)) || got["has_more"] != false {
		t.Errorf("get_task_events full = %v %v", isErr, got)
	}
	isErr, got = w.tool(t, "get_task_events", `{"task_id":"`+a+`","full":true,"limit":`+strconv.Itoa(n-1)+`}`)
	if isErr || !reflect.DeepEqual(got["events"], any(newest[:n-1])) || got["has_more"] != true {
		t.Errorf("get_task_events limit %d = %v %v", n-1, isErr, got)
	}
	if !reflect.DeepEqual(newest[:2], restList("/tasks/"+a+"/events?order=desc&limit=2")) {
		t.Errorf("REST newest first differs")
	}

	// Without full the long note is cut cleanly, and the rest is as REST returns it.
	isErr, got = w.tool(t, "get_task_events", `{"task_id":"`+a+`"}`)
	evs, _ := got["events"].([]any)
	if isErr || len(evs) != n {
		t.Fatalf("get_task_events = %v %v", isErr, got)
	}
	cut := 0
	for i, ev := range evs {
		note, _ := ev.(map[string]any)["note"].(string)
		want, _ := newest[i].(map[string]any)["note"].(string)
		if want != long {
			if !reflect.DeepEqual(ev, newest[i]) {
				t.Errorf("event %d changed: %v", i, ev)
			}
			continue
		}
		cut++
		kept, _, ok := strings.Cut(note, " …[cut: 2000 of 3000 characters")
		if !ok || !utf8.ValidString(note) || kept != long[:len(strings.Repeat("日本", 1000))] {
			t.Errorf("long note not cut cleanly: %q", note[len(note)-120:])
		}
	}
	if cut != 1 {
		t.Errorf("%d long notes", cut)
	}
}
