package workspaceindex

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestUnit_OnDemandIncrementalCost(t *testing.T) {
	h := newHarness(t, Config{})
	opts := h.opts(false)
	opts.Cache = &FileCache{}
	const count = 200
	for i := range count {
		h.write(t, fmt.Sprintf("meeting-%03d.md", i), fmt.Sprintf("Minutes of meeting %d.\nBudget approved.", i))
	}
	build := func(stage string, want int) {
		t.Helper()
		start := time.Now()
		result, err := h.svc.Build(h.ctx, h.root, opts)
		require.NoError(t, err)
		require.Equal(t, want, result.EmbedCalls)
		t.Logf("%s: %v, %d document/probe embedding calls, %d chunks reused", stage, time.Since(start), result.EmbedCalls, result.Plan.ChunksReused)
	}
	build("first search preparation", count+1)
	build("unchanged", 0)
	h.write(t, "meeting-001.md", "The pilot moved to April.")
	build("one edit", 1)
	require.NoError(t, os.Remove(filepath.Join(h.root, "meeting-002.md")))
	build("one deletion", 0)
}
