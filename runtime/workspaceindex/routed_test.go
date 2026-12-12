package workspaceindex_test

import (
	"context"
	"github.com/contenox/runtime/runtime/internal/ragtest"
	"os"
	"path/filepath"
	"testing"

	"github.com/contenox/runtime/runtime/ollamatokenizer"
	"github.com/contenox/runtime/runtime/workspaceindex"

	"github.com/stretchr/testify/require"
)

type routeEmbedder struct{}

func (routeEmbedder) Embed(context.Context, string) ([]float32, error) {
	return []float32{1, 0, 0}, nil
}

func TestUnit_RoutedServiceRequiresConfiguredEmbedding(t *testing.T) {
	ctx, store := ragtest.Store(t)
	svc, err := workspaceindex.NewRouted(store, ollamatokenizer.NewEstimateTokenizer(), func(context.Context) (workspaceindex.EmbeddingRoute, error) {
		return workspaceindex.EmbeddingRoute{}, workspaceindex.ErrEmbeddingNotConfigured
	})
	require.NoError(t, err)
	_, err = svc.Plan(ctx, t.TempDir(), workspaceindex.BuildOptions{WorkspaceID: "ws-test"})
	require.ErrorIs(t, err, workspaceindex.ErrEmbeddingNotConfigured)
}

func TestUnit_RoutedStatusReportsMissingIndexBeforeEmbeddingSetup(t *testing.T) {
	ctx, store := ragtest.Store(t)
	svc, err := workspaceindex.NewRouted(store, ollamatokenizer.NewEstimateTokenizer(), func(context.Context) (workspaceindex.EmbeddingRoute, error) {
		return workspaceindex.EmbeddingRoute{}, workspaceindex.ErrEmbeddingNotConfigured
	})
	require.NoError(t, err)
	_, err = svc.Status(ctx, "ws-test")
	require.ErrorIs(t, err, workspaceindex.ErrNoIndex)
}

func TestUnit_RoutedServicePreservesLocalAndRemoteRoutes(t *testing.T) {
	ctx, store := ragtest.Store(t)
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "source.go"), []byte("package source\n\nfunc Answer() int { return 42 }\n"), 0o600))
	route := workspaceindex.EmbeddingRoute{Provider: "modeld", Model: "local-embed", Fingerprint: "local-contract", Revision: "local-revision", Dimension: 3, Embedder: routeEmbedder{}}
	svc, err := workspaceindex.NewRouted(store, ollamatokenizer.NewEstimateTokenizer(), func(context.Context) (workspaceindex.EmbeddingRoute, error) {
		return route, nil
	})
	require.NoError(t, err)
	local, err := svc.Build(ctx, root, workspaceindex.BuildOptions{WorkspaceID: "ws-test"})
	require.NoError(t, err)
	require.Equal(t, "modeld", local.Plan.EmbedProvider)
	require.Equal(t, "local-embed", local.Plan.EmbedModel)

	route = workspaceindex.EmbeddingRoute{Provider: "openai", Model: "remote-embed", Fingerprint: "remote-contract", Revision: "remote-revision", Dimension: 3, Embedder: routeEmbedder{}}
	remote, err := svc.Plan(ctx, root, workspaceindex.BuildOptions{WorkspaceID: "ws-test"})
	require.NoError(t, err)
	require.True(t, remote.CutOver)
	require.Equal(t, "openai", remote.EmbedProvider)
	require.Equal(t, "remote-embed", remote.EmbedModel)
	_, err = svc.Query(ctx, "ws-test", "answer", 5)
	require.ErrorIs(t, err, workspaceindex.ErrEmbeddingRouteChanged)
}
