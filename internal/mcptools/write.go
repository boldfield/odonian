package mcptools

import (
	"context"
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
	res, err := a.Call(ctx, "transition_task", input)
	if err != nil {
		return nil, nil, err
	}
	return toolResult(res), nil, nil
}
