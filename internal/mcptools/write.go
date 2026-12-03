package mcptools

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type taskInput struct {
	TaskID string `json:"task_id" jsonschema:"the task id"`
}

type transitionInput struct {
	TaskID string `json:"task_id" jsonschema:"the task id"`
	To     string `json:"to" jsonschema:"ready, blocked or failed; review only when the task is in checks"`
	Note   string `json:"note,omitempty" jsonschema:"why the task is being moved"`
}

// taskCall returns the tool function for an operation that takes only a task id.
func (a *Adapter) taskCall(op string) func(context.Context, *mcp.CallToolRequest, taskInput) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, in taskInput) (*mcp.CallToolResult, any, error) {
		res, err := a.Call(ctx, op, map[string]any{"id": in.TaskID, "task_id": in.TaskID})
		if err != nil {
			return nil, nil, err
		}
		return toolResult(res), nil, nil
	}
}

// transitionTask is narrower than the REST endpoint: the target must be ready, blocked or failed
// (or review from checks), and the task must be neither a review task nor a merge task. The
// task is read first; the REST handler then applies its own state rules.
func (a *Adapter) transitionTask(ctx context.Context, _ *mcp.CallToolRequest, in transitionInput) (*mcp.CallToolResult, any, error) {
	input := map[string]any{"id": in.TaskID, "task_id": in.TaskID, "to": in.To}
	if in.Note != "" {
		input["note"] = in.Note
	}
	refuse := func(code, message string) (*mcp.CallToolResult, any, error) {
		res := errorResult(403, code, message)
		a.audit(ctx, "transition_task", input, res.Status, time.Now())
		return toolResult(res), nil, nil
	}
	switch in.To {
	case "ready", "blocked", "failed", "review":
	default:
		return refuse("TARGET_NOT_ALLOWED", fmt.Sprintf("transition_task cannot move a task to %q", in.To))
	}
	cur, err := a.Call(ctx, "get_task", map[string]any{"id": in.TaskID, "task_id": in.TaskID})
	if err != nil {
		return nil, nil, err
	}
	if cur.IsError || cur.Truncated {
		return toolResult(cur), nil, nil
	}
	task, _ := cur.Value.(map[string]any)
	kind, _ := task["kind"].(string)
	state, _ := task["state"].(string)
	// The store marks review and merge tasks with kind "review" and "merge"; work tasks are "implement".
	if kind == "review" || kind == "merge" {
		return refuse("TASK_KIND_NOT_ALLOWED", fmt.Sprintf("transition_task does not act on %s tasks", kind))
	}
	if in.To == "review" && state != "checks" {
		return refuse("TARGET_NOT_ALLOWED", "transition_task can move a task to review only from checks")
	}
	return a.callTool(ctx, "transition_task", input)
}

// updateTaskFields are the update_task inputs, in addition to task_id, that PATCH /tasks/{id}
// distinguishes by presence.
var updateTaskFields = []string{"review_models", "depends_on", "await_checks"}

// updateTaskSchema is written by hand: a field typed here would reject the null the REST
// handler answers for itself, and a struct would lose the difference between absent and null.
var updateTaskSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"task_id":       map[string]any{"type": "string", "description": "the task to update (id or unique prefix)"},
		"review_models": map[string]any{"description": "non-empty array of reviewer models; retires active reviewers"},
		"depends_on":    map[string]any{"description": "array of task ids that replaces the dependencies; [] clears them, absent leaves them"},
		"await_checks":  map[string]any{"description": "boolean; false turns it off, absent leaves it"},
	},
	"required":             []string{"task_id"},
	"additionalProperties": false,
}

// updateTask passes each provided field to PATCH /tasks/{id} as raw JSON, so absent, null, an
// empty list and false reach the REST handler as they were sent.
func (a *Adapter) updateTask(ctx context.Context, _ *mcp.CallToolRequest, in map[string]json.RawMessage) (*mcp.CallToolResult, any, error) {
	var taskID string
	if raw, ok := in["task_id"]; ok {
		_ = json.Unmarshal(raw, &taskID)
	}
	input := map[string]any{"id": taskID, "task_id": taskID}
	provided := false
	for _, name := range updateTaskFields {
		if raw, ok := in[name]; ok {
			input[name] = raw
			provided = true
		}
	}
	if taskID == "" || !provided {
		res := errorResult(400, "INVALID_INPUT", "task_id and at least one of review_models, depends_on, await_checks are required")
		a.audit(ctx, "update_task", input, res.Status, time.Now())
		return toolResult(res), nil, nil
	}
	return a.callTool(ctx, "update_task", input)
}

func (a *Adapter) callTool(ctx context.Context, op string, input map[string]any) (*mcp.CallToolResult, any, error) {
	res, err := a.Call(ctx, op, input)
	if err != nil {
		return nil, nil, err
	}
	return toolResult(res), nil, nil
}

type setTaskPriorityInput struct {
	TaskID    string `json:"task_id" jsonschema:"the task whose priority to set"`
	Priority  int64  `json:"priority" jsonschema:"manual priority, 1 to 1000"`
	ActionKey string `json:"action_key" jsonschema:"caller-chosen key; reuse the same key when retrying the same action"`
	Reason    string `json:"reason" jsonschema:"why the priority changes"`
}

type moveTaskToFrontInput struct {
	TaskID    string `json:"task_id" jsonschema:"the task to move to the front"`
	ActionKey string `json:"action_key" jsonschema:"caller-chosen key; reuse the same key when retrying the same action"`
	Reason    string `json:"reason" jsonschema:"why the task moves"`
}

func (a *Adapter) priorityCall(ctx context.Context, op, taskID, actionKey, reason string, extra map[string]any) (*mcp.CallToolResult, any, error) {
	input := map[string]any{"id": taskID, "task_id": taskID, "action_key": actionKey, "reason": reason}
	for k, v := range extra {
		input[k] = v
	}
	if taskID == "" || actionKey == "" || reason == "" {
		res := errorResult(400, "INVALID_INPUT", "task_id, action_key and reason are required")
		a.audit(ctx, op, input, res.Status, time.Now())
		return toolResult(res), nil, nil
	}
	return a.callTool(ctx, op, input)
}

func (a *Adapter) setTaskPriority(ctx context.Context, _ *mcp.CallToolRequest, in setTaskPriorityInput) (*mcp.CallToolResult, any, error) {
	return a.priorityCall(ctx, "set_task_priority", in.TaskID, in.ActionKey, in.Reason, map[string]any{"priority": in.Priority})
}

func (a *Adapter) moveTaskToFront(ctx context.Context, _ *mcp.CallToolRequest, in moveTaskToFrontInput) (*mcp.CallToolResult, any, error) {
	return a.priorityCall(ctx, "move_task_to_front", in.TaskID, in.ActionKey, in.Reason, nil)
}
