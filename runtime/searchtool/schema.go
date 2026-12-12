package searchtool

import (
	"context"
	"fmt"

	"github.com/contenox/runtime/runtime/taskengine"
	"github.com/getkin/kin-openapi/openapi3"
)

// Both the model descriptor and OpenAPI contract use this description.
const searchToolDoc = "Find passages in the files selected for this workspace index using keyword and semantic search. " +
	"Ask a question in any language or supply an exact identifier. Each call updates the index from eligible files and returns matching text with file:line-range citations. " +
	"Re-read a citation marked stale before using it."

// searchProperty is one workspace_search argument: name, JSON Schema type, the
// description the model reads, and whether the tool refuses without it.
type searchProperty struct {
	name        string
	typ         string
	description string
	required    bool
}

// searchProperties is the single source of truth for workspace_search's
// arguments. lim is the effective policy, so what the model is told the
// ceiling is and what a call actually enforces cannot disagree.
func searchProperties(lim limits) []searchProperty {
	return []searchProperty{
		{
			name:        "question",
			typ:         "string",
			description: "What to find: a question (\"where is retry backoff explained\") or the exact identifier, config key or error string you are looking for. Ranking fuses keyword and meaning, so a rare symbol pasted verbatim is a strong query — include it as-is rather than describing it.",
			required:    true,
		},
		{
			name:        "top_k",
			typ:         "integer",
			description: fmt.Sprintf("Maximum citations to return (default %d, ceiling %d). The result is also capped at ~%d tokens overall and says how many hits it withheld.", clampTopK(0, lim.topKMax), lim.topKMax, lim.resultTokenBudget),
		},
	}
}

// searchRequired renders the table's required set, in table order.
func searchRequired(lim limits) []string {
	var out []string
	for _, p := range searchProperties(lim) {
		if p.required {
			out = append(out, p.name)
		}
	}
	return out
}

// searchToolParameters renders the table as the descriptor's JSON Schema —
// what actually reaches the provider.
func searchToolParameters(lim limits) map[string]any {
	props := make(map[string]any, len(searchProperties(lim)))
	for _, p := range searchProperties(lim) {
		props[p.name] = map[string]any{"type": p.typ, "description": p.description}
	}
	return map[string]any{
		"type":       "object",
		"properties": props,
		"required":   searchRequired(lim),
	}
}

// searchRequestSchema renders the same table as the published OpenAPI request
// schema.
func searchRequestSchema(lim limits) *openapi3.SchemaRef {
	props := make(map[string]*openapi3.SchemaRef, len(searchProperties(lim)))
	for _, p := range searchProperties(lim) {
		props[p.name] = &openapi3.SchemaRef{Value: &openapi3.Schema{
			Type:        &openapi3.Types{p.typ},
			Description: p.description,
		}}
	}
	return &openapi3.SchemaRef{Value: &openapi3.Schema{
		Type:       &openapi3.Types{openapi3.TypeObject},
		Properties: props,
		Required:   searchRequired(lim),
	}}
}

func (h *tools) GetToolsForToolsByName(ctx context.Context, name string) ([]taskengine.Tool, error) {
	lim := limitsFrom(ctx, h.name)
	allTools := []taskengine.Tool{
		{
			Type: "function",
			Function: taskengine.FunctionTool{
				Name:        ToolSearch,
				Description: searchToolDoc,
				Parameters:  searchToolParameters(lim),
			},
		},
	}

	if name == ToolsProviderName || name == "" {
		return allTools, nil
	}
	for _, t := range allTools {
		if t.Function.Name == name {
			return []taskengine.Tool{t}, nil
		}
	}
	return nil, fmt.Errorf("searchtool: unknown tool %q", echoName(name))
}

// GetSchemasForSupportedTools publishes the toolset's OpenAPI 3.1 contract:
// workspace_search's request and response. The request schema is rendered from
// the same property table the descriptor renders (searchProperties), so the
// declared contract and what the model receives cannot drift. The response is
// the Result payload — including the empty-hits-plus-note shape a workspace
// with no index answers with, which is a result and not an error.
func (h *tools) GetSchemasForSupportedTools(ctx context.Context) (map[string]*openapi3.T, error) {
	lim := limitsFrom(ctx, h.name)
	schema := &openapi3.T{
		OpenAPI: "3.1.0",
		Info: &openapi3.Info{
			Title:       "Workspace Search Tools",
			Description: searchToolDoc,
			Version:     "1.0.0",
		},
		Paths: openapi3.NewPaths(),
		Components: &openapi3.Components{
			Schemas: map[string]*openapi3.SchemaRef{
				"WorkspaceSearchRequest":  searchRequestSchema(lim),
				"WorkspaceSearchResponse": searchResponseSchema(),
			},
		},
	}
	return map[string]*openapi3.T{ToolsProviderName: schema}, nil
}

// searchHitSchema is one ranked citation (Hit).
func searchHitSchema() *openapi3.SchemaRef {
	return &openapi3.SchemaRef{Value: &openapi3.Schema{
		Type:        &openapi3.Types{openapi3.TypeObject},
		Description: "One ranked citation.",
		Properties: map[string]*openapi3.SchemaRef{
			"citation":   searchString("The \"path:startLine-endLine\" form — the part to copy into an answer."),
			"path":       searchString("Workspace-relative path of the file the chunk came from."),
			"start_line": searchInt("First line of the cited range, 1-based."),
			"end_line":   searchInt("Last line of the cited range, inclusive."),
			"score":      {Value: &openapi3.Schema{Type: &openapi3.Types{openapi3.TypeNumber}, Description: "The rank-fusion score, rounded to four decimal places — a sum over the keyword and meaning legs of 1/(60 + that leg's rank), not a similarity. Comparable within one result, not across questions."}},
			"stale":      {Value: &openapi3.Schema{Type: &openapi3.Types{openapi3.TypeBoolean}, Description: "True when the file changed after it was indexed, so this text may no longer be what is on disk. Absent means the file is unchanged since indexing."}},
			"text":       searchString("The matching chunk. Clipped to the per-hit cap when it is long, with a trailing count of the characters not shown."),
			"truncated":  {Value: &openapi3.Schema{Type: &openapi3.Types{openapi3.TypeBoolean}, Description: "True when this chunk was clipped. Absent means it is whole."}},
		},
		Required: []string{"citation", "path", "start_line", "end_line", "score", "text"},
	}}
}

// searchResponseSchema is the Result payload Exec returns as DataTypeJSON. A
// refused or failed call returns an error instead, so nothing here is a
// failure marker.
func searchResponseSchema() *openapi3.SchemaRef {
	return &openapi3.SchemaRef{Value: &openapi3.Schema{
		Type: &openapi3.Types{openapi3.TypeObject},
		Properties: map[string]*openapi3.SchemaRef{
			"question": searchString("The question that produced these citations, echoed back clamped, so a transcript stays attributable."),
			"hits":     {Value: &openapi3.Schema{Type: &openapi3.Types{openapi3.TypeArray}, Items: searchHitSchema(), Description: "The citations, best first. Empty when nothing matched and when the workspace has no index — note says which."}},
			"found":    searchInt("How many hits ranking produced."),
			"shown":    searchInt("How many of them fit the token budget and are in hits. Below found when the budget bit."),
			"stale":    searchInt("How many of the shown hits are flagged stale. Absent when none are."),
			"note":     searchString("What this answer covers and what it leaves out: that no index exists yet and the command to build one, that nothing matched and what the index does not cover, how many hits were withheld and how to narrow, that the question itself was clamped, and how many hits are stale. Absent when there is nothing to say."),
		},
		Required: []string{"question", "hits", "found", "shown"},
	}}
}

// searchString is the common described string property.
func searchString(description string) *openapi3.SchemaRef {
	return &openapi3.SchemaRef{Value: &openapi3.Schema{Type: &openapi3.Types{openapi3.TypeString}, Description: description}}
}

// searchInt is the common described integer property.
func searchInt(description string) *openapi3.SchemaRef {
	return &openapi3.SchemaRef{Value: &openapi3.Schema{Type: &openapi3.Types{openapi3.TypeInteger}, Description: description}}
}
