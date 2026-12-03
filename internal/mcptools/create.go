package mcptools

import (
	"context"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxCreateTasks bounds one create_tasks call.
const maxCreateTasks = 10

type createDocumentInput struct {
	ProjectID string  `json:"project_id" jsonschema:"the project to add the document to"`
	Kind      string  `json:"kind" jsonschema:"design or feature_spec"`
	Title     string  `json:"title,omitempty"`
	Ref       string  `json:"ref,omitempty" jsonschema:"where the document lives, for example a path in the repository"`
	Commit    *string `json:"commit,omitempty"`
}

// taskItem mirrors store.TaskInput, the request type of POST /projects/{id}/tasks.
type taskItem struct {
	Key          string   `json:"key,omitempty" jsonschema:"name other tasks in this batch can use in depends_on"`
	Title        string   `json:"title,omitempty"`
	Spec         string   `json:"spec,omitempty"`
	DocumentID   string   `json:"document_id,omitempty"`
	DependsOn    []string `json:"depends_on,omitempty" jsonschema:"task ids, or keys of tasks in this batch"`
	Model        string   `json:"model,omitempty"`
	ReviewModels []string `json:"review_models,omitempty"`
	AgentMerge   bool     `json:"agent_merge,omitempty"`
	Escalate     *bool    `json:"escalate,omitempty" jsonschema:"defaults to true"`
	Track        string   `json:"track,omitempty" jsonschema:"defaults to build"`
	AwaitChecks  bool     `json:"await_checks,omitempty"`
	Branch       string   `json:"branch,omitempty"`
	Priority     *int64   `json:"priority,omitempty" jsonschema:"1 to 1000, default 500"`
}

type createTasksInput struct {
	ProjectID string     `json:"project_id" jsonschema:"the project to create the tasks in"`
	Tasks     []taskItem `json:"tasks" jsonschema:"at most 10 tasks"`
}

func (a *Adapter) createDocument(ctx context.Context, _ *mcp.CallToolRequest, in createDocumentInput) (*mcp.CallToolResult, any, error) {
	input := map[string]any{"id": in.ProjectID, "project_id": in.ProjectID,
		"kind": in.Kind, "title": in.Title, "ref": in.Ref, "commit": in.Commit}
	res, err := a.Call(ctx, "create_document", input)
	if err != nil {
		return nil, nil, err
	}
	return toolResult(res), nil, nil
}

func (a *Adapter) createTasks(ctx context.Context, _ *mcp.CallToolRequest, in createTasksInput) (*mcp.CallToolResult, any, error) {
	input := map[string]any{"id": in.ProjectID, "project_id": in.ProjectID, "tasks": in.Tasks}
	if len(in.Tasks) > maxCreateTasks {
		res := errorResult(400, "TOO_MANY_TASKS", "create_tasks accepts at most 10 tasks per call; nothing was created")
		a.audit(ctx, "create_tasks", input, res.Status, time.Now())
		return toolResult(res), nil, nil
	}
	res, err := a.Call(ctx, "create_tasks", input)
	if err != nil {
		return nil, nil, err
	}
	if !res.IsError && !res.Truncated {
		res.Value = map[string]any{"tasks": res.Value}
	}
	return toolResult(res), nil, nil
}
