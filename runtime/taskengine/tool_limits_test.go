package taskengine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUnit_TurnToolLimit(t *testing.T) {
	base := WithRuntimeToolsAllowlist(context.Background(), []string{"*", "!browser.navigate"})
	turn := WithToolCallLimit(base, "browser.render_markdown", 2)
	other := WithToolCallLimit(base, "browser.render_markdown", 2)
	require.True(t, reserveToolCall(turn, "browser.render_markdown"))
	require.Equal(t, []string{"browser.navigate"}, RuntimeHiddenTools(turn))
	require.True(t, reserveToolCall(turn, "browser.render_markdown"))
	require.False(t, reserveToolCall(turn, "browser.render_markdown"), "same-batch overrun")
	require.ElementsMatch(t, []string{"browser.navigate", "browser.render_markdown"}, RuntimeHiddenTools(turn))
	require.True(t, reserveToolCall(turn, "browser.preview_screenshot"))
	require.Equal(t, []string{"browser.navigate"}, RuntimeHiddenTools(other))
	require.True(t, reserveToolCall(other, "browser.render_markdown"))
	require.True(t, reserveToolCall(base, "browser.render_markdown"))
	zero := WithToolCallLimit(context.Background(), "one.tool", 0)
	require.Equal(t, []string{"one.tool"}, RuntimeHiddenTools(zero))
}
