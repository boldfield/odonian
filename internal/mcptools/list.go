package mcptools

import (
	"context"
	"encoding/json"
	"sort"
	"time"
	"unicode/utf8"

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

// toolResult converts an adapter result to the MCP result with structured content. The encoded
// result, which carries the value twice (as text and as structured content), is kept within
// maxResultBytes: anything larger is cut off and marked truncated.
func toolResult(res Result) *mcp.CallToolResult {
	var partial string
	if res.Truncated {
		partial = res.Value.(map[string]any)["partial"].(string)
	} else {
		r := buildResult(res.Value, res.IsError)
		if encodedSize(r) <= maxResultBytes {
			return r
		}
		b, _ := json.Marshal(res.Value)
		partial = string(b)
	}
	truncated := func(n int) *mcp.CallToolResult {
		return buildResult(map[string]any{"truncated": true, "partial": cutUTF8(partial, n)}, res.IsError)
	}
	// Find the longest prefix of partial whose encoded result fits; JSON escaping makes the
	// encoded size depend on the content, so measure rather than estimate.
	n := sort.Search(len(partial)+1, func(n int) bool { return encodedSize(truncated(n)) > maxResultBytes }) - 1
	return truncated(max(n, 0))
}

func buildResult(structured any, isError bool) *mcp.CallToolResult {
	text, _ := json.Marshal(structured)
	return &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: string(text)}},
		StructuredContent: structured,
		IsError:           isError,
	}
}

func encodedSize(r *mcp.CallToolResult) int {
	b, _ := json.Marshal(r)
	return len(b)
}

// cutUTF8 returns at most the first n bytes of s, not splitting a character.
func cutUTF8(s string, n int) string {
	if n >= len(s) {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// listCall resolves the limit, asks REST for one row more, and shapes the list result.
func (a *Adapter) listCall(ctx context.Context, op, key string, input map[string]any, limit int) (*mcp.CallToolResult, any, error) {
	res, err := a.listCallResult(ctx, op, key, input, limit)
	if err != nil {
		return nil, nil, err
	}
	return toolResult(res), nil, nil
}

// listCallResult is listCall before the result is converted to MCP form.
func (a *Adapter) listCallResult(ctx context.Context, op, key string, input map[string]any, limit int) (Result, error) {
	if limit == 0 {
		limit = defaultListLimit
	}
	if limit < 1 || limit > maxListLimit {
		res := errorResult(400, "INVALID_LIMIT", "limit must be an integer from 1 to 200")
		a.audit(ctx, op, input, res.Status, time.Now())
		return res, nil
	}
	input["limit"] = limit + 1
	res, err := a.Call(ctx, op, input)
	if err != nil || res.IsError || res.Truncated {
		return res, err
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
	return res, nil
}

func (a *Adapter) listProjects(ctx context.Context, _ *mcp.CallToolRequest, in listProjectsInput) (*mcp.CallToolResult, any, error) {
	return a.listCall(ctx, "list_projects", "projects", map[string]any{}, in.Limit)
}

func (a *Adapter) listDocuments(ctx context.Context, _ *mcp.CallToolRequest, in listDocumentsInput) (*mcp.CallToolResult, any, error) {
	return a.listCall(ctx, "list_documents", "documents", map[string]any{"id": in.ProjectID, "project_id": in.ProjectID}, in.Limit)
}
