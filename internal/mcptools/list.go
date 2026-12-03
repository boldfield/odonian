package mcptools

import (
	"context"
	"encoding/json"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultListLimit = 100
	maxListLimit     = 200
)

type listProjectsInput struct {
	Limit int `json:"limit,omitempty" jsonschema:"maximum rows to return, 1 to 200 (default 100)"`
}

type listDocumentsInput struct {
	ProjectID string `json:"project_id" jsonschema:"the project whose documents to list"`
	Limit     int    `json:"limit,omitempty" jsonschema:"maximum rows to return, 1 to 200 (default 100)"`
}

// toolResult converts an adapter result to the MCP result with structured content.
func toolResult(res Result) *mcp.CallToolResult {
	structured := res.Value
	if res.Truncated {
		structured = map[string]any{"truncated": true, "partial": res.Value.(map[string]any)["partial"]}
	}
	text, _ := json.Marshal(structured)
	return &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: string(text)}},
		StructuredContent: structured,
		IsError:           res.IsError,
	}
}

// listCall resolves the limit, asks REST for one row more, and shapes the list result.
func (a *Adapter) listCall(ctx context.Context, op, key string, input map[string]any, limit int) (*mcp.CallToolResult, any, error) {
	if limit == 0 {
		limit = defaultListLimit
	}
	if limit < 1 || limit > maxListLimit {
		res := errorResult(400, "INVALID_LIMIT", "limit must be an integer from 1 to 200")
		a.audit(ctx, op, input, res.Status, time.Now())
		return toolResult(res), nil, nil
	}
	input["limit"] = limit + 1
	res, err := a.Call(ctx, op, input)
	if err != nil {
		return nil, nil, err
	}
	if res.IsError || res.Truncated {
		return toolResult(res), nil, nil
	}
	rows, _ := res.Value.([]any)
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	if rows == nil {
		rows = []any{}
	}
	res.Value = map[string]any{key: rows, "has_more": hasMore}
	return toolResult(res), nil, nil
}

func (a *Adapter) listProjects(ctx context.Context, _ *mcp.CallToolRequest, in listProjectsInput) (*mcp.CallToolResult, any, error) {
	return a.listCall(ctx, "list_projects", "projects", map[string]any{}, in.Limit)
}

func (a *Adapter) listDocuments(ctx context.Context, _ *mcp.CallToolRequest, in listDocumentsInput) (*mcp.CallToolResult, any, error) {
	return a.listCall(ctx, "list_documents", "documents", map[string]any{"id": in.ProjectID, "project_id": in.ProjectID}, in.Limit)
}
