package mcptools

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultTaskLimit = 50
	// maxEventText is the length, in characters, to which an event's note, findings and
	// disputes are cut unless the caller asks for the full text.
	maxEventText = 2000
)

type listTasksInput struct {
	ProjectID         string `json:"project_id" jsonschema:"the project whose tasks to list"`
	State             string `json:"state,omitempty" jsonschema:"required: only tasks in this state"`
	Kind              string `json:"kind,omitempty" jsonschema:"only tasks of this kind: implement, review or merge"`
	Model             string `json:"model,omitempty" jsonschema:"only tasks for this model tier"`
	Assignee          string `json:"assignee,omitempty" jsonschema:"only tasks assigned to this agent"`
	IncludeArchived   bool   `json:"include_archived,omitempty" jsonschema:"include archived tasks"`
	IncludeSuperseded bool   `json:"include_superseded,omitempty" jsonschema:"include superseded tasks"`
	Limit             int    `json:"limit,omitempty" jsonschema:"maximum rows to return, 1 to 200 (default 50)"`
}

type getTaskInput struct {
	TaskID string `json:"task_id" jsonschema:"the task id, or a unique prefix of it"`
}

type getTaskEventsInput struct {
	TaskID string `json:"task_id" jsonschema:"the task id, or a unique prefix of it"`
	Limit  int    `json:"limit,omitempty" jsonschema:"maximum rows to return, 1 to 200 (default 50)"`
	Full   bool   `json:"full,omitempty" jsonschema:"return notes, findings and disputes whole instead of cut to 2000 characters"`
}

func (a *Adapter) listTasks(ctx context.Context, _ *mcp.CallToolRequest, in listTasksInput) (*mcp.CallToolResult, any, error) {
	if in.State == "" {
		res := errorResult(400, "INVALID_STATE", "state is required")
		a.audit(ctx, "list_tasks", map[string]any{"project_id": in.ProjectID}, res.Status, time.Now())
		return toolResult(res), nil, nil
	}
	input := map[string]any{"id": in.ProjectID, "project_id": in.ProjectID, "state": in.State, "fields": "summary"}
	for k, v := range map[string]string{"kind": in.Kind, "model": in.Model, "assignee": in.Assignee} {
		if v != "" {
			input[k] = v
		}
	}
	input["include_archived"] = in.IncludeArchived
	input["include_superseded"] = in.IncludeSuperseded
	return a.listCall(ctx, "list_tasks", "tasks", input, orDefault(in.Limit, defaultTaskLimit))
}

func (a *Adapter) getTask(ctx context.Context, _ *mcp.CallToolRequest, in getTaskInput) (*mcp.CallToolResult, any, error) {
	res, err := a.Call(ctx, "get_task", map[string]any{"id": in.TaskID, "task_id": in.TaskID})
	if err != nil {
		return nil, nil, err
	}
	return toolResult(res), nil, nil
}

func (a *Adapter) getTaskEvents(ctx context.Context, _ *mcp.CallToolRequest, in getTaskEventsInput) (*mcp.CallToolResult, any, error) {
	input := map[string]any{"id": in.TaskID, "task_id": in.TaskID, "order": "desc"}
	res, err := a.listCallResult(ctx, "get_task_events", "events", input, orDefault(in.Limit, defaultTaskLimit))
	if err != nil {
		return nil, nil, err
	}
	if !in.Full && !res.IsError && !res.Truncated {
		if m, ok := res.Value.(map[string]any); ok {
			events, _ := m["events"].([]any)
			for _, e := range events {
				if ev, ok := e.(map[string]any); ok {
					cutEvent(ev)
				}
			}
		}
	}
	return toolResult(res), nil, nil
}

func orDefault(n, def int) int {
	if n == 0 {
		return def
	}
	return n
}

// cutEvent cuts the long text fields of a decoded event in place.
func cutEvent(ev map[string]any) {
	for _, field := range []string{"note", "findings", "disputes"} {
		switch v := ev[field].(type) {
		case nil:
		case string:
			ev[field] = cutText(v)
		default:
			// Structured values are measured as their JSON text; when too long they are
			// replaced by the cut text, which is no longer JSON.
			b, err := json.Marshal(v)
			if err == nil && len([]rune(string(b))) > maxEventText {
				ev[field] = cutText(string(b))
			}
		}
	}
}

// cutText keeps the first maxEventText characters of s and appends a marker saying how many
// were dropped. It counts and cuts whole characters.
func cutText(s string) string {
	r := []rune(s)
	if len(r) <= maxEventText {
		return s
	}
	return fmt.Sprintf("%s… [cut: %d more characters; pass full: true for the whole text]", string(r[:maxEventText]), len(r)-maxEventText)
}
