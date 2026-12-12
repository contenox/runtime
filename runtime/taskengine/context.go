package taskengine

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"sync/atomic"

	libmodelprovider "github.com/contenox/runtime/runtime/modelrepo"
)

type templateVarsKey struct{}

const TemplateVarModelPinned = "model_pinned"

func WithTemplateVars(ctx context.Context, vars map[string]string) context.Context {
	if vars == nil {
		return ctx
	}
	return context.WithValue(ctx, templateVarsKey{}, vars)
}

func TemplateVarsFromContext(ctx context.Context) (map[string]string, error) {
	v, ok := ctx.Value(templateVarsKey{}).(map[string]string)
	if !ok {
		return nil, fmt.Errorf("template vars not set in context")
	}
	return v, nil
}

func MergeTemplateVars(ctx context.Context, overlay map[string]string) context.Context {
	base := make(map[string]string)
	if existing, err := TemplateVarsFromContext(ctx); err == nil && existing != nil {
		maps.Copy(base, existing)
	}
	maps.Copy(base, overlay)
	return WithTemplateVars(ctx, base)
}

func WithRequestedContextLength(ctx context.Context, contextLength int) context.Context {
	return libmodelprovider.WithRequestedContextLength(ctx, contextLength)
}

func RequestedContextLengthFromContext(ctx context.Context) int {
	return libmodelprovider.RequestedContextLengthFromContext(ctx)
}

type runtimeToolsAllowlistKey struct{}

type runtimeToolsAllowlist struct {
	list []string
}

func WithRuntimeToolsAllowlist(ctx context.Context, allowlist []string) context.Context {
	return context.WithValue(ctx, runtimeToolsAllowlistKey{}, runtimeToolsAllowlist{list: allowlist})
}

type toolLimitsKey struct{}
type toolLimits map[string]*atomic.Int32

// WithToolCallLimit bounds a named tool for the lifetime of a single turn.
// Counts survive context shifts and are never shared between chat turns.
func WithToolCallLimit(ctx context.Context, name string, calls int32) context.Context {
	limits, _ := ctx.Value(toolLimitsKey{}).(toolLimits)
	next := make(toolLimits, len(limits)+1)
	maps.Copy(next, limits)
	next[name] = new(atomic.Int32)
	next[name].Store(calls)
	return context.WithValue(ctx, toolLimitsKey{}, next)
}

func reserveToolCall(ctx context.Context, name string) bool {
	limits, _ := ctx.Value(toolLimitsKey{}).(toolLimits)
	remaining := limits[name]
	return remaining == nil || remaining.Add(-1) >= 0
}

func RuntimeHiddenTools(ctx context.Context) []string {
	list, _ := RuntimeToolsAllowlistFromContext(ctx)
	var hidden []string
	limits, _ := ctx.Value(toolLimitsKey{}).(toolLimits)
	for tool, remaining := range limits {
		if remaining.Load() <= 0 {
			hidden = append(hidden, tool)
		}
	}
	for _, entry := range list {
		if name, isExcluded := strings.CutPrefix(entry, "!"); isExcluded && strings.Contains(name, ".") {
			hidden = append(hidden, name)
		}
	}
	return hidden
}

func RuntimeToolsAllowlistFromContext(ctx context.Context) ([]string, bool) {
	v, ok := ctx.Value(runtimeToolsAllowlistKey{}).(runtimeToolsAllowlist)
	if !ok {
		return nil, false
	}
	return v.list, true
}

type contextKey string

const (
	ContextKeyOutputByteLimit contextKey = "output_byte_limit"
	ContextKeyToolCallID      contextKey = "tool_call_id"
	ContextKeyToolArgsMissing contextKey = "tool_args_missing"
)

func WithToolArgsMissing(ctx context.Context, missing bool) context.Context {
	return context.WithValue(ctx, ContextKeyToolArgsMissing, missing)
}

func ToolArgsMissingFromContext(ctx context.Context) bool {
	missing, _ := ctx.Value(ContextKeyToolArgsMissing).(bool)
	return missing
}

type edgeCountsKey struct{}

func WithEdgeCounts(ctx context.Context, counts map[string]int) context.Context {
	return context.WithValue(ctx, edgeCountsKey{}, counts)
}

func EdgeCountsFromContext(ctx context.Context) map[string]int {
	v, _ := ctx.Value(edgeCountsKey{}).(map[string]int)
	return v
}
