package mcptools

import (
	"context"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// transitionTargets are the states transition_task may move a task to. review is allowed only
// from checks, the operator bypass of the checks gate.
var transitionTargets = map[string]bool{"ready": true, "blocked": true, "failed": true, "review": true}

type taskIDInput struct {
	TaskID string `json:"task_id" jsonschema:"the task (id or unique prefix)"`
}

type transitionTaskInput struct {
	TaskID string `json:"task_id" jsonschema:"the task to transition (id or unique prefix)"`
	To     string `json:"to" jsonschema:"ready, blocked or failed; or review when the task is in checks"`
	Note   string `json:"note,omitempty" jsonschema:"why the task moves"`
}

func (a *Adapter) taskCall(ctx context.Context, op, taskID string) (*mcp.CallToolResult, any, error) {
	return a.callTool(ctx, op, map[string]any{"id": taskID, "task_id": taskID})
}

func (a *Adapter) promoteTask(ctx context.Context, _ *mcp.CallToolRequest, in taskIDInput) (*mcp.CallToolResult, any, error) {
	return a.taskCall(ctx, "promote_task", in.TaskID)
}

func (a *Adapter) holdTask(ctx context.Context, _ *mcp.CallToolRequest, in taskIDInput) (*mcp.CallToolResult, any, error) {
	return a.taskCall(ctx, "hold_task", in.TaskID)
}

func (a *Adapter) releaseTask(ctx context.Context, _ *mcp.CallToolRequest, in taskIDInput) (*mcp.CallToolResult, any, error) {
	return a.taskCall(ctx, "release_task", in.TaskID)
}

// transitionTask is narrower than POST /tasks/{id}/transition: it refuses a target other than
// ready, blocked, failed, or review from checks, and any task whose kind is not implement (review
// and merge tasks). Whether the transition is legal from the task's state is the REST handler's
// decision. It writes one audit line however many calls it makes, and the read and the transition
// share the one deadline of the tool call.
func (a *Adapter) transitionTask(ctx context.Context, _ *mcp.CallToolRequest, in transitionTaskInput) (*mcp.CallToolResult, any, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	input := map[string]any{"id": in.TaskID, "task_id": in.TaskID, "to": in.To}
	if in.Note != "" {
		input["note"] = in.Note
	}
	refuse := func(res Result) (*mcp.CallToolResult, any, error) {
		a.audit(ctx, "transition_task", input, res.Status, start)
		return toolResult(res), nil, nil
	}
	if !transitionTargets[in.To] {
		return refuse(errorResult(http.StatusForbidden, "TARGET_NOT_ALLOWED",
			"transition_task can move a task only to ready, blocked or failed, or to review from checks"))
	}

	cur, err := a.call(ctx, "read_task", map[string]any{"id": in.TaskID})
	if err != nil {
		return nil, nil, err
	}
	if cur.IsError {
		return refuse(cur)
	}
	task, _ := cur.Value.(map[string]any)
	id, _ := task["id"].(string)
	kind, _ := task["kind"].(string)
	state, _ := task["state"].(string)
	if id == "" {
		return refuse(errorResult(http.StatusInternalServerError, "TASK_READ_ERROR", "could not read the task"))
	}
	if kind != "implement" {
		return refuse(errorResult(http.StatusForbidden, "TASK_KIND_NOT_ALLOWED",
			"transition_task acts only on work tasks; this task's kind is "+kind))
	}
	if in.To == "review" && state != "checks" {
		return refuse(errorResult(http.StatusForbidden, "TARGET_NOT_ALLOWED",
			"transition_task can move a task to review only from checks; this task is "+state))
	}

	// Transition the task that was read, not whatever the prefix resolves to by now.
	input["id"] = id
	res, err := a.call(ctx, "transition_task", input)
	if err != nil {
		return nil, nil, err
	}
	a.audit(ctx, "transition_task", input, res.Status, start)
	return toolResult(res), nil, nil
}
