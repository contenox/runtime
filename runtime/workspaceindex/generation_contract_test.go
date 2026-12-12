package workspaceindex_test

import (
	"context"
	"github.com/contenox/runtime/runtime/internal/ragtest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/contenox/runtime/libdbexec"
	"github.com/contenox/runtime/runtime/ollamatokenizer"
	"github.com/contenox/runtime/runtime/runtimetypes"
	"github.com/contenox/runtime/runtime/workspaceindex"
	"github.com/stretchr/testify/require"
)

func TestUnit_IndexGenerationPersistsContractAndRebuildsSameNameReplacement(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	require.NoError(t, workspaceindex.SeedIndexRules(root))
	require.NoError(t, os.WriteFile(filepath.Join(root, workspaceindex.IndexRulesPath), []byte("*.go"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "source.go"), []byte("package source\nfunc Answer() int { return 42 }\n"), 0o600))
	path := filepath.Join(t.TempDir(), "index.db")
	db, err := libdbexec.NewSQLiteDBManager(ctx, path, runtimetypes.SchemaSQLite)
	require.NoError(t, err)
	store := runtimetypes.New(db.WithoutTransaction())
	route := workspaceindex.EmbeddingRoute{Provider: "connection:remote", Model: "same-name", Fingerprint: "artifact-and-contract-a", Revision: "revision-a", Dimension: 3, Embedder: routeEmbedder{}}
	resolve := func(context.Context) (workspaceindex.EmbeddingRoute, error) { return route, nil }
	index, err := workspaceindex.NewRouted(store, ollamatokenizer.NewEstimateTokenizer(), resolve)
	require.NoError(t, err)
	first, err := index.Build(ctx, root, workspaceindex.BuildOptions{WorkspaceID: "workspace"})
	require.NoError(t, err)
	require.NoError(t, db.Close())
	db, err = libdbexec.NewSQLiteDBManager(ctx, path, runtimetypes.SchemaSQLite)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	store = runtimetypes.New(db.WithoutTransaction())
	index, err = workspaceindex.NewRouted(store, ollamatokenizer.NewEstimateTokenizer(), resolve)
	require.NoError(t, err)
	status, err := index.Status(ctx, "workspace")
	require.NoError(t, err)
	require.Equal(t, first.ConfigID, status.ConfigID)
	require.Equal(t, route.Fingerprint, status.EmbeddingFingerprint)
	route.Fingerprint, route.Revision = "artifact-and-contract-b", "revision-b"
	_, err = index.Status(ctx, "workspace")
	require.ErrorIs(t, err, workspaceindex.ErrEmbeddingRouteChanged)
	_, err = index.Query(ctx, "workspace", "Answer", 3)
	require.ErrorIs(t, err, workspaceindex.ErrEmbeddingRouteChanged)
	plan, err := index.Plan(ctx, root, workspaceindex.BuildOptions{WorkspaceID: "workspace"})
	require.NoError(t, err)
	require.True(t, plan.CutOver)
	second, err := index.Build(ctx, root, workspaceindex.BuildOptions{WorkspaceID: "workspace"})
	require.NoError(t, err)
	require.NotEqual(t, first.ConfigID, second.ConfigID)
	hits, err := index.Query(ctx, "workspace", "Answer", 3)
	require.NoError(t, err)
	require.NotEmpty(t, hits)
	require.Equal(t, "source.go", hits[0].Path)
	route.Dimension = 4
	_, err = index.Build(ctx, root, workspaceindex.BuildOptions{WorkspaceID: "workspace"})
	require.ErrorIs(t, err, runtimetypes.ErrVectorDimensionMismatch)
	active, err := store.GetActiveWorkspaceIndexConfig(ctx, "workspace")
	require.NoError(t, err)
	require.Equal(t, second.ConfigID, active.ID)
}

type changingEmbedder struct {
	change func()
}

func (e changingEmbedder) Embed(context.Context, string) ([]float32, error) {
	e.change()
	return []float32{1, 0, 0}, nil
}

func TestUnit_IndexGenerationRejectsChangesDuringEmbedding(t *testing.T) {
	for _, change := range []string{"connection", "fingerprint", "revision"} {
		t.Run(change, func(t *testing.T) {
			ctx, store := ragtest.Store(t)
			root := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(root, "source.go"), []byte("package source\n"), 0o600))
			var mu sync.Mutex
			route := workspaceindex.EmbeddingRoute{Provider: "connection:a", Model: "same-name", Fingerprint: "contract", Revision: "1", Dimension: 3}
			route.Embedder = changingEmbedder{change: func() {
				mu.Lock()
				defer mu.Unlock()
				switch change {
				case "connection":
					route.Provider = "connection:b"
				case "fingerprint":
					route.Fingerprint = "other-contract"
				case "revision":
					route.Revision = "2"
				}
			}}
			index, err := workspaceindex.NewRouted(store, ollamatokenizer.NewEstimateTokenizer(), func(context.Context) (workspaceindex.EmbeddingRoute, error) {
				mu.Lock()
				defer mu.Unlock()
				return route, nil
			})
			require.NoError(t, err)
			_, err = index.Build(ctx, root, workspaceindex.BuildOptions{WorkspaceID: "workspace"})
			require.ErrorIs(t, err, workspaceindex.ErrEmbeddingRouteChanged)
			_, err = store.GetActiveWorkspaceIndexConfig(ctx, "workspace")
			require.ErrorIs(t, err, libdbexec.ErrNotFound)
		})
	}
}
