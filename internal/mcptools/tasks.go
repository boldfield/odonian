package mcptools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultTaskLimit = 50
	// maxEventText is the characters of an event's note, findings or disputes kept unless full.
	maxEventText = 2000
)

type listTasksInput struct {
	ProjectID string `json:"project_id" jsonschema:"the project whose tasks to list"`
	// State is checked by the tool rather than the schema, so a missing state is reported, and
	// audited, the way every other input error is.
	State             string `json:"state,omitempty" jsonschema:"required: the task state to list, for example ready or in_progress"`
	Kind              string `json:"kind,omitempty" jsonschema:"implement, review or merge"`
	Model             string `json:"model,omitempty"`
	Assignee          string `json:"assignee,omitempty"`
	IncludeArchived   bool   `json:"include_archived,omitempty"`
	IncludeSuperseded bool   `json:"include_superseded,omitempty"`
	Limit             int    `json:"limit,omitempty" jsonschema:"maximum rows to return, 1 to 200 (default 50)"`
}

type getTaskInput struct {
	TaskID string `json:"task_id" jsonschema:"the task id or a unique prefix"`
}

type getTaskEventsInput struct {
	TaskID string `json:"task_id" jsonschema:"the task id or a unique prefix"`
	Limit  int    `json:"limit,omitempty" jsonschema:"maximum events to return, 1 to 200 (default 50)"`
	Full   bool   `json:"full,omitempty" jsonschema:"return notes, findings and disputes whole instead of cut to 2000 characters"`
}

func (a *Adapter) listTasks(ctx context.Context, _ *mcp.CallToolRequest, in listTasksInput) (*mcp.CallToolResult, any, error) {
	input := map[string]any{"id": in.ProjectID, "project_id": in.ProjectID, "state": in.State, "fields": "summary"}
	if in.State == "" {
		res := errorResult(400, "INVALID_STATE", "state is required")
		a.audit(ctx, "list_tasks", input, res.Status, time.Now())
		return toolResult(res), nil, nil
	}
	for name, v := range map[string]string{"kind": in.Kind, "model": in.Model, "assignee": in.Assignee} {
		if v != "" {
			input[name] = v
		}
	}
	if in.IncludeArchived {
		input["include_archived"] = true
	}
	if in.IncludeSuperseded {
		input["include_superseded"] = true
	}
	return a.listCall(ctx, "list_tasks", "tasks", input, in.Limit, defaultTaskLimit, nil)
}

func (a *Adapter) getTask(ctx context.Context, _ *mcp.CallToolRequest, in getTaskInput) (*mcp.CallToolResult, any, error) {
	return a.callTool(ctx, "get_task", map[string]any{"id": in.TaskID, "task_id": in.TaskID})
}

func (a *Adapter) getTaskEvents(ctx context.Context, _ *mcp.CallToolRequest, in getTaskEventsInput) (*mcp.CallToolResult, any, error) {
	input := map[string]any{"id": in.TaskID, "task_id": in.TaskID, "order": "desc"}
	var row func(any) any
	if !in.Full {
		row = cutEvent
	}
	return a.listCall(ctx, "get_task_events", "events", input, in.Limit, defaultTaskLimit, row)
}

// cutEvent cuts a decoded event's note, findings and disputes to maxEventText characters each.
// Findings and disputes that are cut come back as their JSON text, cut, rather than as JSON.
func cutEvent(v any) any {
	ev, ok := v.(map[string]any)
	if !ok {
		return v
	}
	for _, key := range []string{"note", "findings", "disputes"} {
		switch f := ev[key].(type) {
		case nil:
		case string:
			ev[key] = cutText(f)
		default:
			var b bytes.Buffer
			enc := json.NewEncoder(&b)
			enc.SetEscapeHTML(false)
			if enc.Encode(f) != nil {
				continue
			}
			if text := strings.TrimSuffix(b.String(), "\n"); utf8.RuneCountInString(text) > maxEventText {
				ev[key] = cutText(text)
			}
		}
	}
	return ev
}

// cutText returns s whole if it has at most maxEventText characters, and otherwise its first
// maxEventText characters followed by a marker saying it was cut.
func cutText(s string) string {
	n := utf8.RuneCountInString(s)
	if n <= maxEventText {
		return s
	}
	i, kept := 0, 0
	for kept < maxEventText {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
		kept++
	}
	return s[:i] + fmt.Sprintf(" …[cut: %d of %d characters shown; call with full: true for the whole text]", maxEventText, n)
}
