package mcptools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
)

const (
	// maxResultBytes bounds a tool result: the REST body kept, and the encoded MCP result.
	maxResultBytes = 256 * 1024
	// callTimeout is the deadline for one tool call.
	callTimeout = 30 * time.Second
)

// Operation is one entry in the adapter's table: the REST route a tool calls and how tool
// input maps onto the request.
type Operation struct {
	Method  string
	Pattern string
	// PathValues, Query and BodyFields name the input fields that become path values, query
	// parameters and members of the JSON request body.
	PathValues []string
	Query      []string
	BodyFields []string
	// Body names the input field sent as the whole JSON request body, for routes whose body is
	// not an object.
	Body string
	// Actor marks a REST body that has an actor field; the adapter sets it from the token.
	Actor bool
	// MaxBody bounds the REST body kept; 0 means maxResultBytes and noBodyCap keeps it all. A
	// tool that shrinks the decoded value before toolResult caps it uses noBodyCap, so the raw
	// size never discards a result that would fit once shrunk.
	MaxBody int
}

// noBodyCap is Operation.MaxBody for keeping the whole REST body.
const noBodyCap = -1

// operations is the fixed table. Nothing outside it can be called through the adapter.
var operations = map[string]Operation{
	"list_projects": {Method: http.MethodGet, Pattern: "/projects", Query: []string{"limit"}},
	"list_documents": {Method: http.MethodGet, Pattern: "/projects/{id}/documents",
		PathValues: []string{"id"}, Query: []string{"limit"}},
	"list_tasks": {Method: http.MethodGet, Pattern: "/projects/{id}/tasks", PathValues: []string{"id"},
		Query: []string{"state", "kind", "model", "assignee", "include_archived", "include_superseded", "fields", "limit"}},
	"get_task": {Method: http.MethodGet, Pattern: "/tasks/{id}", PathValues: []string{"id"}},
	// Rows are bounded by limit in the database; get_task_events cuts each event's text before
	// toolResult applies the result cap.
	"get_task_events": {Method: http.MethodGet, Pattern: "/tasks/{id}/events", PathValues: []string{"id"},
		Query: []string{"limit", "order"}, MaxBody: noBodyCap},
	"create_document": {Method: http.MethodPost, Pattern: "/projects/{id}/documents",
		PathValues: []string{"id"}, BodyFields: []string{"kind", "title", "ref", "commit"}},
	"create_tasks": {Method: http.MethodPost, Pattern: "/projects/{id}/tasks",
		PathValues: []string{"id"}, Body: "tasks"},
	"update_task": {Method: http.MethodPatch, Pattern: "/tasks/{id}", PathValues: []string{"id"},
		BodyFields: []string{"review_models", "depends_on", "await_checks"}, Actor: true},
	"promote_task": {Method: http.MethodPost, Pattern: "/tasks/{id}/promote", PathValues: []string{"id"}, Actor: true},
	"hold_task":    {Method: http.MethodPost, Pattern: "/tasks/{id}/hold", PathValues: []string{"id"}, Actor: true},
	"release_task": {Method: http.MethodPost, Pattern: "/tasks/{id}/release", PathValues: []string{"id"}, Actor: true},
	"transition_task": {Method: http.MethodPost, Pattern: "/tasks/{id}/transition", PathValues: []string{"id"},
		BodyFields: []string{"to", "note"}, Actor: true},
	// read_task is how transition_task reads a task's kind and state before transitioning it. It
	// is get_task without the cap: its body is never returned, and a cut body would hide the task.
	"read_task": {Method: http.MethodGet, Pattern: "/tasks/{id}", PathValues: []string{"id"}, MaxBody: noBodyCap},
	"set_task_priority": {Method: http.MethodPost, Pattern: "/tasks/{id}/priority/set", PathValues: []string{"id"},
		BodyFields: []string{"priority", "action_key", "reason"}, Actor: true},
	"move_task_to_front": {Method: http.MethodPost, Pattern: "/tasks/{id}/priority/front", PathValues: []string{"id"},
		BodyFields: []string{"action_key", "reason"}, Actor: true},
}

// Adapter calls REST handlers in process on behalf of tool calls.
type Adapter struct {
	handlers map[string]http.HandlerFunc
	logger   *slog.Logger
	timeout  time.Duration
}

// NewAdapter returns an adapter over handlers, keyed by route pattern as "METHOD path".
// A nil logger discards the audit lines.
func NewAdapter(handlers map[string]http.HandlerFunc, logger *slog.Logger) *Adapter {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Adapter{handlers: handlers, logger: logger, timeout: callTimeout}
}

// Result is the outcome of one operation.
type Result struct {
	Status    int
	IsError   bool
	Truncated bool
	// Value is the decoded JSON body of a 2xx response, or the REST error object otherwise.
	// When Truncated, it holds the cut-off text under "partial".
	Value any
}

type capture struct {
	mu     sync.Mutex
	header http.Header
	status int
	body   bytes.Buffer
	// max is the body size kept: one byte more is captured to detect a cut. Negative keeps all.
	max int
}

func (c *capture) Header() http.Header { return c.header }

func (c *capture) WriteHeader(code int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.status == 0 {
		c.status = code
	}
}

func (c *capture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.status == 0 {
		c.status = http.StatusOK
	}
	if c.max < 0 {
		c.body.Write(p)
	} else if room := c.max + 1 - c.body.Len(); room > 0 {
		c.body.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// Call runs the named operation with input and returns its result. The audit line is written
// whatever the outcome.
func (a *Adapter) Call(ctx context.Context, name string, input map[string]any) (Result, error) {
	start := time.Now()
	res, err := a.call(ctx, name, input)
	if err != nil {
		return Result{}, err
	}
	a.audit(ctx, name, input, res.Status, start)
	return res, nil
}

// call runs the named operation without writing the audit line, for a tool that makes more than
// one call and audits once.
func (a *Adapter) call(ctx context.Context, name string, input map[string]any) (Result, error) {
	op, ok := operations[name]
	if !ok {
		return Result{}, fmt.Errorf("unknown operation %q", name)
	}
	handler := a.handlers[op.Method+" "+op.Pattern]
	if handler == nil {
		return Result{}, fmt.Errorf("operation %q has no handler", name)
	}
	info := auth.TokenInfoFromContext(ctx)
	if info == nil {
		return Result{}, fmt.Errorf("not signed in")
	}
	login, _ := info.Extra[ExtraLogin].(string)
	return a.run(ctx, op, handler, login, input), nil
}

// audit writes the one log line for a tool call: who, which tool, the project or task id, the
// status and the duration. Never the arguments or the result.
func (a *Adapter) audit(ctx context.Context, name string, input map[string]any, status int, start time.Time) {
	var login, id string
	if info := auth.TokenInfoFromContext(ctx); info != nil {
		login, _ = info.Extra[ExtraLogin].(string)
		id = info.UserID
	}
	attrs := []any{
		slog.String("login", login),
		slog.String("github_id", id),
		slog.String("tool", name),
	}
	for _, key := range []string{"project_id", "task_id"} {
		if v, ok := input[key].(string); ok && v != "" {
			attrs = append(attrs, slog.String(key, v))
		}
	}
	attrs = append(attrs, slog.Int("status", status), slog.Int64("duration_ms", time.Since(start).Milliseconds()))
	a.logger.InfoContext(ctx, "mcp tool call", attrs...)
}

func (a *Adapter) run(ctx context.Context, op Operation, handler http.HandlerFunc, login string, input map[string]any) Result {
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	// A tool that makes more than one call may have spent its deadline before this one.
	if ctx.Err() != nil {
		return errorResult(http.StatusGatewayTimeout, "TIMEOUT", "the operation did not finish within "+a.timeout.String())
	}

	path := op.Pattern
	for _, name := range op.PathValues {
		path = strings.ReplaceAll(path, "{"+name+"}", url.PathEscape(fmt.Sprint(input[name])))
	}
	query := url.Values{}
	for _, name := range op.Query {
		if v, ok := input[name]; ok && v != nil {
			query.Set(name, fmt.Sprint(v))
		}
	}
	var body *bytes.Reader
	if op.Body != "" {
		b, _ := json.Marshal(input[op.Body])
		body = bytes.NewReader(b)
	} else if len(op.BodyFields) > 0 || op.Actor {
		m := map[string]any{}
		for _, name := range op.BodyFields {
			if v, ok := input[name]; ok {
				m[name] = v
			}
		}
		if op.Actor {
			m["actor"] = "mcp:" + login
		}
		b, _ := json.Marshal(m)
		body = bytes.NewReader(b)
	}

	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var req *http.Request
	var err error
	if body != nil {
		req, err = http.NewRequestWithContext(ctx, op.Method, target, body)
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
	} else {
		req, err = http.NewRequestWithContext(ctx, op.Method, target, nil)
	}
	if err != nil {
		return errorResult(http.StatusInternalServerError, "REQUEST_ERROR", "could not build the request")
	}
	for _, name := range op.PathValues {
		req.SetPathValue(name, fmt.Sprint(input[name]))
	}

	maxBody := op.MaxBody
	if maxBody == 0 {
		maxBody = maxResultBytes
	}
	w := &capture{header: http.Header{}, max: maxBody}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if recover() != nil {
				w.mu.Lock()
				w.status = http.StatusInternalServerError
				w.body.Reset()
				w.mu.Unlock()
			}
		}()
		handler(w, req)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return errorResult(http.StatusGatewayTimeout, "TIMEOUT", "the operation did not finish within "+a.timeout.String())
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	status := w.status
	if status == 0 {
		status = http.StatusOK
	}
	raw := w.body.Bytes()
	truncated := maxBody >= 0 && len(raw) > maxBody
	if truncated {
		raw = raw[:maxBody]
	}
	res := Result{Status: status, IsError: status < 200 || status > 299, Truncated: truncated}
	if truncated {
		res.Value = map[string]any{"partial": string(raw)}
		return res
	}
	var v any
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &v); err != nil {
			v = map[string]any{"message": string(raw)}
		}
	}
	if res.IsError {
		res.Value = restError(status, v)
	} else {
		res.Value = v
	}
	return res
}

// restError returns the contents of a REST error body, {"error": {...}}.
func restError(status int, v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		if e, ok := m["error"].(map[string]any); ok {
			return e
		}
		return m
	}
	return map[string]any{"code": "HTTP_" + strconv.Itoa(status), "message": http.StatusText(status)}
}

func errorResult(status int, code, message string) Result {
	return Result{Status: status, IsError: true, Value: map[string]any{"code": code, "message": message}}
}
