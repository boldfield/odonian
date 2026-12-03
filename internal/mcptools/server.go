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
			Name:        "create_document",
			Description: "Registers a document (a design or feature spec) in a project.",
		}, a.createDocument)
		mcp.AddTool(s, &mcp.Tool{
			Name: "create_tasks",
			Description: "Creates a batch of up to 10 tasks in one project; depends_on may name other tasks in the batch by key. " +
				"If the response is lost the outcome is unknown: there is no idempotency key, so a blind retry can create the batch twice. " +
				"List the document's tasks before retrying.",
		}, a.createTasks)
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
