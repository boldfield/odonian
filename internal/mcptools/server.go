// Package mcptools builds the MCP server and holds its tools.
// See docs/features/mcp-server.md.
package mcptools

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ExtraLogin is the TokenInfo.Extra key under which the verifier stores the GitHub login.
const ExtraLogin = "login"

// NewServer returns the MCP server with every tool registered.
func NewServer(a *Adapter) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "odonian", Version: "1.0.0"}, nil)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "whoami",
		Description: "Returns the signed-in GitHub login and numeric id. Use it to check a connection.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, whoami)
	// Without an adapter there is nothing for the REST-backed tools to call.
	if a != nil {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "list_projects",
			Description: "Lists projects. Returns up to limit rows and has_more when there are more.",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		}, a.listProjects)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "list_documents",
			Description: "Lists a project's documents. Returns up to limit rows and has_more when there are more.",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		}, a.listDocuments)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "promote_task",
			Description: "Moves a task from backlog to ready.",
			Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(false)},
		}, a.taskCall("promote_task"))
		mcp.AddTool(s, &mcp.Tool{
			Name:        "hold_task",
			Description: "Holds a task so it is not picked up or aggregated.",
			Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(false)},
		}, a.taskCall("hold_task"))
		mcp.AddTool(s, &mcp.Tool{
			Name:        "release_task",
			Description: "Releases a held task. Releasing a held task can trigger review aggregation.",
			Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(false)},
		}, a.taskCall("release_task"))
		mcp.AddTool(s, &mcp.Tool{
			Name: "transition_task",
			Description: "Moves an ordinary work task to ready, blocked or failed, or to review when it is in checks. " +
				"It cannot move a task to done, approved or in_progress, and refuses review and merge tasks.",
			Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(true)},
		}, a.transitionTask)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "create_document",
			Description: "Registers a document (a design or feature spec) in a project.",
			Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(false)},
		}, a.createDocument)
		mcp.AddTool(s, &mcp.Tool{
			Name: "create_tasks",
			Description: "Creates a batch of up to 10 tasks in one project; depends_on may name other tasks in the batch by key. " +
				"If the response is lost the outcome is unknown: there is no idempotency key, so a blind retry can create the batch twice. " +
				"List the document's tasks before retrying.",
			Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(false)},
		}, a.createTasks)
		mcp.AddTool(s, &mcp.Tool{
			Name: "update_task",
			Description: "Updates a task's review_models, depends_on and/or await_checks; at least one is required. " +
				"Destructive: depends_on replaces all dependencies ([] clears them) and review_models retires active reviewers. " +
				"A field left out is unchanged.",
			InputSchema: updateTaskSchema,
			Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(true)},
		}, a.updateTask)
		mcp.AddTool(s, &mcp.Tool{
			Name: "set_task_priority",
			Description: "Sets a task's manual priority (1 to 1000). action_key is yours to choose; reuse the same action_key " +
				"when retrying the same action, and use a new one for a new action.",
			Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(false)},
		}, a.setTaskPriority)
		mcp.AddTool(s, &mcp.Tool{
			Name: "move_task_to_front",
			Description: "Moves a task's topic to the front of the queue. action_key is yours to choose; reuse the same " +
				"action_key when retrying the same action, and use a new one for a new action.",
			Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(false)},
		}, a.moveTaskToFront)
	}
	return s
}

// Handler serves the MCP endpoint: stateless, with JSON responses and no server-initiated messages.
func Handler(a *Adapter) http.Handler {
	s := NewServer(a)
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}

type whoamiInput struct{}

type whoamiOutput struct {
	Login string `json:"login"`
	ID    int64  `json:"id"`
}

func whoami(ctx context.Context, _ *mcp.CallToolRequest, _ whoamiInput) (*mcp.CallToolResult, whoamiOutput, error) {
	info := auth.TokenInfoFromContext(ctx)
	if info == nil {
		return nil, whoamiOutput{}, fmt.Errorf("not signed in")
	}
	id, err := strconv.ParseInt(info.UserID, 10, 64)
	if err != nil {
		return nil, whoamiOutput{}, fmt.Errorf("invalid user id")
	}
	login, _ := info.Extra[ExtraLogin].(string)
	return nil, whoamiOutput{Login: login, ID: id}, nil
}

func boolPtr(b bool) *bool { return &b }
