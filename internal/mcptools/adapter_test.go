package mcptools

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
)

type toolResp struct {
	Result struct {
		IsError           bool           `json:"isError"`
		StructuredContent map[string]any `json:"structuredContent"`
	} `json:"result"`
}

// callTool drives a tool over the MCP handler with a verified token for login "octo", id 42.
func callTool(t *testing.T, a *Adapter, name, args string) toolResp {
	t.Helper()
	raw := callToolRaw(t, a, name, args)
	var r toolResp
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return r
}

// callToolRaw is callTool returning the JSON-RPC response body undecoded.
func callToolRaw(t *testing.T, a *Adapter, name, args string) []byte {
	t.Helper()
	verify := func(context.Context, string, *http.Request) (*auth.TokenInfo, error) {
		return &auth.TokenInfo{UserID: "42", Expiration: time.Now().Add(time.Hour),
			Extra: map[string]any{ExtraLogin: "octo"}}, nil
	}
	h := auth.RequireBearerToken(verify, nil)(Handler(a))
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer x")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	return rec.Body.Bytes()
}

func projectsAdapter(h http.HandlerFunc, logger *slog.Logger) *Adapter {
	return NewAdapter(map[string]http.HandlerFunc{"GET /projects": h}, logger)
}

func TestHasMoreExactlyWhenMoreRowsExist(t *testing.T) {
	const rows = 5
	a := projectsAdapter(func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		out := []map[string]int{}
		for i := 0; i < min(n, rows); i++ {
			out = append(out, map[string]int{"i": i})
		}
		json.NewEncoder(w).Encode(out)
	}, nil)
	for limit, want := range map[int]bool{4: true, 5: false, 6: false} {
		r := callTool(t, a, "list_projects", `{"limit":`+strconv.Itoa(limit)+`}`)
		got := r.Result.StructuredContent
		if got["has_more"] != want || len(got["projects"].([]any)) != min(limit, rows) {
			t.Errorf("limit %d: %v", limit, got)
		}
	}
	if r := callTool(t, a, "list_projects", `{"limit":201}`); !r.Result.IsError || r.Result.StructuredContent["code"] != "INVALID_LIMIT" {
		t.Errorf("limit 201: %+v", r)
	}
}

func TestRESTErrorBecomesToolError(t *testing.T) {
	a := NewAdapter(map[string]http.HandlerFunc{"GET /projects/{id}/documents": func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		w.Write([]byte(`{"error":{"code":"NOT_FOUND","message":"project not found","candidates":["a","b"]}}`))
	}}, nil)
	r := callTool(t, a, "list_documents", `{"project_id":"nope"}`)
	sc := r.Result.StructuredContent
	if !r.Result.IsError || sc["code"] != "NOT_FOUND" || sc["message"] != "project not found" || sc["candidates"] == nil {
		t.Errorf("result: %+v", r)
	}
}

func TestUnknownOperationCannotBeInvoked(t *testing.T) {
	called := false
	a := NewAdapter(map[string]http.HandlerFunc{"GET /secret": func(http.ResponseWriter, *http.Request) { called = true }}, nil)
	ctx := tokenContext(t, "1", "")
	if _, err := a.Call(ctx, "secret", nil); err == nil {
		t.Error("unknown operation was accepted")
	}
	if _, err := a.Call(ctx, "GET /secret", nil); err == nil {
		t.Error("route pattern was accepted as an operation")
	}
	if called {
		t.Error("handler outside the table ran")
	}
}

func TestOversizedResultIsTruncated(t *testing.T) {
	// Bodies over the limit, one under it that doubles past it as text plus structured content,
	// and one whose JSON escaping inflates the encoded size.
	for name, body := range map[string]string{
		"over":    `["` + strings.Repeat("x", 300*1024) + `"]`,
		"doubled": `["` + strings.Repeat("x", 200*1024) + `"]`,
		"escaped": `["` + strings.Repeat(`\"<>`, 60*1024) + `"]`,
	} {
		a := projectsAdapter(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) }, nil)
		raw := callToolRaw(t, a, "list_projects", `{}`)
		var r struct {
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatalf("%s: decode: %v", name, err)
		}
		if len(r.Result) > maxResultBytes {
			t.Errorf("%s: encoded result is %d bytes, over %d", name, len(r.Result), maxResultBytes)
		}
		var tr toolResp
		json.Unmarshal(raw, &tr)
		sc := tr.Result.StructuredContent
		partial, _ := sc["partial"].(string)
		if sc["truncated"] != true || len(partial) < 64*1024 {
			t.Errorf("%s: truncated=%v partial=%d", name, sc["truncated"], len(partial))
		}
	}
}

func TestDeadlineProducesErrorResult(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	a := projectsAdapter(func(w http.ResponseWriter, r *http.Request) { <-release }, nil)
	a.timeout = 50 * time.Millisecond
	r := callTool(t, a, "list_projects", `{}`)
	if !r.Result.IsError || r.Result.StructuredContent["code"] != "TIMEOUT" {
		t.Errorf("result: %+v", r)
	}
}

func TestAuditLineHasNoArguments(t *testing.T) {
	var buf bytes.Buffer
	a := NewAdapter(map[string]http.HandlerFunc{"GET /projects/{id}/documents": func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"title":"secret-result"}]`))
	}}, slog.New(slog.NewTextHandler(&buf, nil)))
	callTool(t, a, "list_documents", `{"project_id":"proj-1","limit":7}`)
	line := buf.String()
	for _, want := range []string{"login=octo", "github_id=42", "tool=list_documents", "project_id=proj-1", "status=200", "duration_ms="} {
		if !strings.Contains(line, want) {
			t.Errorf("audit line missing %q: %s", want, line)
		}
	}
	if strings.Contains(line, "secret-result") || strings.Contains(line, "limit") || strings.Count(line, "\n") != 1 {
		t.Errorf("audit line leaks or is not one line: %s", line)
	}
}

func TestInvalidLimitIsAudited(t *testing.T) {
	var buf bytes.Buffer
	called := false
	a := NewAdapter(map[string]http.HandlerFunc{"GET /projects/{id}/documents": func(w http.ResponseWriter, r *http.Request) {
		called = true
	}}, slog.New(slog.NewTextHandler(&buf, nil)))
	r := callTool(t, a, "list_documents", `{"project_id":"proj-1","limit":201}`)
	if !r.Result.IsError || r.Result.StructuredContent["code"] != "INVALID_LIMIT" || called {
		t.Errorf("result: %+v called=%v", r, called)
	}
	line := buf.String()
	for _, want := range []string{"login=octo", "github_id=42", "tool=list_documents", "project_id=proj-1", "status=400", "duration_ms="} {
		if !strings.Contains(line, want) {
			t.Errorf("audit line missing %q: %s", want, line)
		}
	}
	if strings.Contains(line, "limit") || strings.Count(line, "\n") != 1 {
		t.Errorf("audit line leaks or is not one line: %s", line)
	}
}

func TestActorOverriddenFromToken(t *testing.T) {
	var got map[string]any
	a := NewAdapter(map[string]http.HandlerFunc{"POST /x/{id}": func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		got["id"] = r.PathValue("id")
		w.Write([]byte(`{}`))
	}}, nil)
	op := Operation{Method: "POST", Pattern: "/x/{id}", PathValues: []string{"id"}, BodyFields: []string{"actor", "note"}, Actor: true}
	operations["test_actor"] = op
	defer delete(operations, "test_actor")
	ctx := tokenContext(t, "42", "octo")
	if _, err := a.Call(ctx, "test_actor", map[string]any{"id": "t1", "actor": "root", "note": "n"}); err != nil {
		t.Fatal(err)
	}
	if got["actor"] != "mcp:octo" || got["id"] != "t1" || got["note"] != "n" {
		t.Errorf("body = %v", got)
	}
}

// tokenContext returns a context carrying verified token info, built through the SDK middleware.
func tokenContext(t *testing.T, id, login string) context.Context {
	t.Helper()
	verify := func(context.Context, string, *http.Request) (*auth.TokenInfo, error) {
		return &auth.TokenInfo{UserID: id, Expiration: time.Now().Add(time.Hour), Extra: map[string]any{ExtraLogin: login}}, nil
	}
	var ctx context.Context
	h := auth.RequireBearerToken(verify, nil)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctx = r.Context() }))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer x")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if ctx == nil {
		t.Fatal("no context")
	}
	return ctx
}

func TestListTasksRequestsSummariesAndRequiresState(t *testing.T) {
	var q map[string][]string
	called := 0
	a := NewAdapter(map[string]http.HandlerFunc{"GET /projects/{id}/tasks": func(w http.ResponseWriter, r *http.Request) {
		called++
		q = r.URL.Query()
		w.Write([]byte(`[{"id":"t1"},{"id":"t2"},{"id":"t3"}]`))
	}}, nil)
	r := callTool(t, a, "list_tasks", `{"project_id":"p","state":"ready","kind":"implement","limit":2}`)
	got := r.Result.StructuredContent
	if got["has_more"] != true || len(got["tasks"].([]any)) != 2 {
		t.Errorf("result: %v", got)
	}
	if q["fields"][0] != "summary" || q["state"][0] != "ready" || q["kind"][0] != "implement" || q["limit"][0] != "3" {
		t.Errorf("query: %v", q)
	}
	called = 0
	raw := callToolRaw(t, a, "list_tasks", `{"project_id":"p"}`)
	if called != 0 || !strings.Contains(string(raw), "state") {
		t.Errorf("missing state: called=%d %s", called, raw)
	}
	var e struct {
		Error  *struct{} `json:"error"`
		Result struct {
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	json.Unmarshal(raw, &e)
	if e.Error == nil && !e.Result.IsError {
		t.Errorf("missing state is not an error: %s", raw)
	}
}

func eventsAdapter(events []map[string]any) *Adapter {
	return NewAdapter(map[string]http.HandlerFunc{"GET /tasks/{id}/events": func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if r.URL.Query().Get("order") != "desc" {
			w.WriteHeader(400)
			return
		}
		json.NewEncoder(w).Encode(events[:min(n, len(events))])
	}}, nil)
}

func TestEventsNewestFirstAndHasMore(t *testing.T) {
	a := eventsAdapter([]map[string]any{{"id": "3"}, {"id": "2"}, {"id": "1"}})
	for limit, want := range map[int]bool{2: true, 3: false} {
		got := callTool(t, a, "get_task_events", `{"task_id":"t","limit":`+strconv.Itoa(limit)+`}`).Result.StructuredContent
		ev := got["events"].([]any)
		if got["has_more"] != want || len(ev) != min(limit, 3) || ev[0].(map[string]any)["id"] != "3" {
			t.Errorf("limit %d: %v", limit, got)
		}
	}
}

func TestEventTextIsCutOnCharacters(t *testing.T) {
	long := strings.Repeat("é", 2500)
	a := eventsAdapter([]map[string]any{{
		"id": "1", "note": long, "findings": []string{long}, "disputes": []string{"short"},
	}})
	ev := callTool(t, a, "get_task_events", `{"task_id":"t"}`).Result.StructuredContent["events"].([]any)[0].(map[string]any)
	note := ev["note"].(string)
	if !strings.HasPrefix(note, strings.Repeat("é", 2000)+"…") || strings.Contains(note[:4000], "�") ||
		!strings.Contains(note, "500 more characters") || strings.Count(note, "é") != 2000 {
		t.Errorf("note not cut cleanly: %.80s len=%d", note, len(note))
	}
	if f, ok := ev["findings"].(string); !ok || !strings.Contains(f, "more characters") {
		t.Errorf("findings: %v", ev["findings"])
	}
	if d, ok := ev["disputes"].([]any); !ok || d[0] != "short" {
		t.Errorf("short disputes changed: %v", ev["disputes"])
	}
	full := callTool(t, a, "get_task_events", `{"task_id":"t","full":true}`).Result.StructuredContent["events"].([]any)[0].(map[string]any)
	if full["note"] != long {
		t.Errorf("full note was changed")
	}
}

func TestEventsCutBeforeTheBodyCap(t *testing.T) {
	long := strings.Repeat("x", 6000)
	var events []map[string]any
	for i := 60; i > 0; i-- {
		events = append(events, map[string]any{"id": strconv.Itoa(i), "note": long})
	}
	if b, _ := json.Marshal(events); len(b) <= maxResultBytes {
		t.Fatalf("uncut body is only %d bytes", len(b))
	}
	a := eventsAdapter(events)
	got := callTool(t, a, "get_task_events", `{"task_id":"t"}`).Result.StructuredContent
	ev, ok := got["events"].([]any)
	if !ok || got["truncated"] != nil || len(ev) != 50 || got["has_more"] != true {
		t.Fatalf("result: truncated=%v events=%d has_more=%v", got["truncated"], len(ev), got["has_more"])
	}
	if note := ev[0].(map[string]any)["note"].(string); !strings.Contains(note, "more characters") {
		t.Errorf("note not cut: %.40s", note)
	}
}

func TestEventsCutWhateverTheRawSize(t *testing.T) {
	long := strings.Repeat("x", 170000)
	var events []map[string]any
	for i := 60; i > 0; i-- {
		events = append(events, map[string]any{"id": strconv.Itoa(i), "note": long})
	}
	a := eventsAdapter(events)
	got := callTool(t, a, "get_task_events", `{"task_id":"t"}`).Result.StructuredContent
	ev, ok := got["events"].([]any)
	if !ok || got["truncated"] != nil || len(ev) != 50 || got["has_more"] != true {
		t.Fatalf("result: truncated=%v events=%d has_more=%v", got["truncated"], len(ev), got["has_more"])
	}
}
