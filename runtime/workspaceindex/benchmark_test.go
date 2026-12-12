package workspaceindex

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/contenox/runtime/runtime/internal/ragtest"
	"github.com/contenox/runtime/runtime/ollamatokenizer"
	"github.com/contenox/runtime/runtime/runtimetypes"
	"github.com/stretchr/testify/require"
)

// Measure warm hybrid retrieval separately from network and index construction.
// The same benchmark can use CONTENOX_TEST_RAG_POSTGRES to exercise PostgreSQL.
func BenchmarkHybridSearch5000x1024(b *testing.B) {
	ctx := b.Context()
	db := ragtest.DB(b)
	root := b.TempDir()
	const count = 5000
	lines := make([]string, count)
	for i := range lines {
		lines[i] = fmt.Sprintf("The project team reviewed agenda item %d.", i)
	}
	lines[4672] = "The field pilot decision was approved in April."
	content := []byte(strings.Join(lines, "\n"))
	require.NoError(b, os.WriteFile(filepath.Join(root, "minutes.md"), content, 0600))
	tx, commit, release, err := db.WithTransaction(ctx)
	require.NoError(b, err)
	defer release()
	store := runtimetypes.New(tx)
	cfg := &runtimetypes.WorkspaceIndexConfig{ID: "bench", WorkspaceID: "bench", Root: root, EmbedModel: "fixture", EmbedProvider: "fixture", Dimension: 1024}
	require.NoError(b, store.CreateWorkspaceIndexConfig(ctx, cfg))
	embed := &fakeEmbedder{dim: 1024}
	sha := fileSHA(content)
	for start := 0; start < count; start += 64 {
		var rows []*runtimetypes.WorkspaceChunk
		for i := start; i < min(start+64, count); i++ {
			vector, err := embed.Embed(ctx, lines[i])
			require.NoError(b, err)
			rows = append(rows, &runtimetypes.WorkspaceChunk{ID: fmt.Sprintf("%05d", i), ConfigID: cfg.ID, WorkspaceID: cfg.WorkspaceID, Path: "minutes.md", StartLine: i + 1, EndLine: i + 1, Text: lines[i], Vector: vector, ContentSHA: sha})
		}
		require.NoError(b, store.AppendWorkspaceChunks(ctx, rows...))
	}
	require.NoError(b, commit(ctx))
	index, err := New(runtimetypes.New(db.WithoutTransaction()), embed, ollamatokenizer.NewEstimateTokenizer(), Config{EmbedModel: cfg.EmbedModel, EmbedProvider: cfg.EmbedProvider})
	require.NoError(b, err)
	for b.Loop() {
		hits, err := index.Query(ctx, cfg.WorkspaceID, "field pilot decision", 5)
		require.NoError(b, err)
		require.NotEmpty(b, hits)
		require.Equal(b, 4673, hits[0].StartLine)
	}
}
