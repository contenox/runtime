package workspaceindex_test

import (
	"context"
	"errors"
	"github.com/contenox/runtime/runtime/internal/ragtest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/contenox/runtime/runtime/ollamatokenizer"
	"github.com/contenox/runtime/runtime/runtimetypes"
	"github.com/contenox/runtime/runtime/workspaceindex"
	"github.com/stretchr/testify/require"
)

type generationStore struct {
	runtimetypes.Store
	afterWrite func(context.Context) error
}

func (s generationStore) AppendWorkspaceChunks(ctx context.Context, chunks ...*runtimetypes.WorkspaceChunk) error {
	if err := s.Store.AppendWorkspaceChunks(ctx, chunks...); err != nil {
		return err
	}
	return s.afterWrite(ctx)
}

type generationEmbedder struct {
	fail bool
}

func (e generationEmbedder) Embed(_ context.Context, text string) ([]float32, error) {
	if e.fail && text != "dimension probe" {
		return nil, errors.New("embedding allocation failed")
	}
	return []float32{1, 0, 0}, nil
}

func TestUnit_IndexReplacementActivatesOnlyAfterCompleteCurrentBuild(t *testing.T) {
	for _, failure := range []string{"embedding", "cancel", "route-change", "another-build", "none"} {
		t.Run(failure, func(t *testing.T) {
			ctx, store := ragtest.Store(t)
			root := t.TempDir()
			require.NoError(t, workspaceindex.SeedIndexRules(root))
			require.NoError(t, os.WriteFile(filepath.Join(root, workspaceindex.IndexRulesPath), []byte("*.go"), 0600))
			require.NoError(t, os.WriteFile(filepath.Join(root, "source.go"), []byte("package source\nfunc Answer() int { return 42 }\n"), 0o600))
			route := workspaceindex.EmbeddingRoute{Provider: "connection:a", Model: "same-name", Fingerprint: "artifact-a", Revision: "1", Dimension: 3, Embedder: generationEmbedder{}}
			resolve := func(context.Context) (workspaceindex.EmbeddingRoute, error) { return route, nil }
			index, err := workspaceindex.NewRouted(store, ollamatokenizer.NewEstimateTokenizer(), resolve)
			require.NoError(t, err)
			first, err := index.Build(ctx, root, workspaceindex.BuildOptions{WorkspaceID: "workspace"})
			require.NoError(t, err)
			route.Fingerprint, route.Revision = "artifact-b", "2"
			route.Embedder = generationEmbedder{fail: failure == "embedding"}
			buildCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			expected := first.ConfigID
			wrapped := generationStore{Store: store, afterWrite: func(ctx context.Context) error {
				active, err := store.GetActiveWorkspaceIndexConfig(ctx, "workspace")
				require.NoError(t, err)
				require.Equal(t, first.ConfigID, active.ID, "a pending replacement must not be visible")
				switch failure {
				case "cancel":
					cancel()
				case "route-change":
					route.Revision = "3"
				case "another-build":
					other := *active
					other.ID, other.CreatedAt = "competing-generation", time.Now().UTC().Add(time.Second)
					require.NoError(t, store.CreateWorkspaceIndexConfig(ctx, &other))
					expected = other.ID
				}
				return nil
			}}
			index, err = workspaceindex.NewRouted(wrapped, ollamatokenizer.NewEstimateTokenizer(), resolve)
			require.NoError(t, err)
			var done bool
			report, err := index.Build(buildCtx, root, workspaceindex.BuildOptions{WorkspaceID: "workspace", Progress: func(p workspaceindex.Progress) {
				if p.Phase == workspaceindex.PhaseDone {
					done = true
				}
			}})
			if failure == "none" {
				require.NoError(t, err)
				require.NotEqual(t, first.ConfigID, report.ConfigID)
				expected = report.ConfigID
				require.True(t, done)
			} else {
				require.Error(t, err)
				require.False(t, done, "a failed cutover must not report completion")
			}
			active, err := store.GetActiveWorkspaceIndexConfig(ctx, "workspace")
			require.NoError(t, err)
			require.Equal(t, expected, active.ID)
			count, err := store.CountWorkspaceChunks(ctx, first.ConfigID)
			require.NoError(t, err)
			require.EqualValues(t, first.ChunksWritten, count)
		})
	}
}
