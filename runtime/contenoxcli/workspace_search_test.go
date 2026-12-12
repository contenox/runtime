package contenoxcli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/contenox/runtime/libbus"
	"github.com/contenox/runtime/libtracker"
	"github.com/contenox/runtime/runtime/enginesvc"
	"github.com/contenox/runtime/runtime/hitlservice"
	"github.com/contenox/runtime/runtime/inferencesetup"
	"github.com/contenox/runtime/runtime/internal/ragtest"
	"github.com/contenox/runtime/runtime/modelrepo"
	"github.com/contenox/runtime/runtime/modelrepo/scriptedtest"
	"github.com/contenox/runtime/runtime/runtimestate"
	"github.com/contenox/runtime/runtime/runtimetypes"
	"github.com/contenox/runtime/runtime/searchtool"
	"github.com/contenox/runtime/runtime/taskengine"
	"github.com/contenox/runtime/runtime/workspaceindex"
	"github.com/stretchr/testify/require"
)

type fixtureReadPolicy struct{}

func (fixtureReadPolicy) Evaluate(_ context.Context, _, _ string, args map[string]any) (hitlservice.EvaluationResult, error) {
	action := hitlservice.ActionAllow
	if filepath.Base(args["path"].(string)) == "private.md" {
		action = hitlservice.ActionDeny
	}
	return hitlservice.EvaluationResult{Action: action}, nil
}

func TestUnit_WorkspaceSearchCollectsSupersededPassagesOnCall(t *testing.T) {
	ctx := t.Context()
	db := ragtest.DB(t)
	tx, commit, release, err := db.WithTransaction(ctx)
	require.NoError(t, err)
	defer release()
	store := runtimetypes.New(tx)
	stamp := time.Now().UTC().Truncate(time.Second)
	for _, entry := range []struct{ id, workspace string }{
		{"old", "pilot"}, {"active", "pilot"}, {"other", "research"},
	} {
		cfg := &runtimetypes.WorkspaceIndexConfig{ID: entry.id, WorkspaceID: entry.workspace, EmbedModel: "fixture", EmbedProvider: "fixture", Dimension: 1, CreatedAt: stamp}
		if entry.id == "active" {
			require.NoError(t, store.StageWorkspaceIndexConfig(ctx, cfg))
		} else {
			require.NoError(t, store.CreateWorkspaceIndexConfig(ctx, cfg))
		}
		chunk := &runtimetypes.WorkspaceChunk{ID: entry.id + "-chunk", ConfigID: entry.id, WorkspaceID: entry.workspace, Path: "minutes.md", StartLine: 1, EndLine: 1, Text: "fixture", ContentSHA: "digest", Vector: []float32{1}}
		require.NoError(t, store.AppendWorkspaceChunks(ctx, chunk))
	}
	require.NoError(t, store.ActivateWorkspaceIndexConfig(ctx, "active", "old"))
	current, err := store.GetActiveWorkspaceIndexConfig(ctx, "pilot")
	require.NoError(t, err)
	require.Equal(t, "active", current.ID)
	require.NoError(t, collectWorkspaceGenerations(ctx, tx, "pilot", "active"))
	for _, table := range []string{"workspace_chunks", "workspace_chunks_fts"} {
		var obsolete, retained int
		require.NoError(t, tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table+" WHERE config_id='old'").Scan(&obsolete))
		require.Zero(t, obsolete)
		require.NoError(t, tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table+" WHERE config_id IN ('active','other')").Scan(&retained))
		require.Equal(t, 2, retained)
	}
	require.NoError(t, commit(ctx))
}

func TestUnit_WorkspaceSearchRoleControlsIndexingAndExposure(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := OpenDBAt(ctx, path)
	require.NoError(t, err)
	defer db.Close()
	script := filepath.Join(t.TempDir(), "model.json")
	require.NoError(t, os.WriteFile(script, []byte(`{"model":"scripted-test","embed_dimensions":8,"turns":[{"text":"ok"}]}`), 0600))
	require.NoError(t, runtimetypes.New(db.WithoutTransaction()).CreateBackend(ctx, &runtimetypes.Backend{ID: "fixture", Name: "fixture", Type: modelrepo.ScriptedTestBackendType, BaseURL: script}))
	bus := libbus.NewSQLite(db.WithoutTransaction())
	defer bus.Close()
	tracker := libtracker.NoopTracker{}
	state, err := runtimestate.New(ctx, db, bus, runtimestate.WithAutoDiscoverModels(), runtimestate.WithTracker(tracker))
	require.NoError(t, err)
	require.NoError(t, state.RunBackendCycle(ctx))
	engine, err := enginesvc.Build(ctx, db, enginesvc.Config{State: state, Bus: bus, Tracker: tracker, SkipBackendCycle: true})
	require.NoError(t, err)
	defer engine.Stop()
	tools := map[string]taskengine.ToolsRepo{}
	s := registerWorkspaceSearch(tools, db, path, func(context.Context) (string, error) { return root, nil }, func() *enginesvc.Engine { return engine })
	s.policy = fixtureReadPolicy{}
	defer s.close()
	require.NoError(t, os.WriteFile(filepath.Join(root, "pilot.md"), []byte("original trial"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "private.md"), []byte("private trial"), 0600))
	tool := tools[searchtool.ToolsProviderName]
	names, err := tool.GetToolsForToolsByName(ctx, searchtool.ToolsProviderName)
	require.NoError(t, err)
	require.Empty(t, names)
	_, err = s.Query(ctx, "", "trial", 5)
	require.ErrorIs(t, err, workspaceindex.ErrEmbeddingNotConfigured)
	require.NoFileExists(t, path+".index.db")
	setup, err := inferencesetup.New(db, state, bus, inferencesetup.RuntimeModelFactory{DB: db, State: state, Bus: bus, Tracker: tracker})
	require.NoError(t, err)
	_, err = setup.Assign(ctx, inferencesetup.Assignment{Role: inferencesetup.RoleEmbedding, Model: scriptedtest.DefaultModelName, Provider: modelrepo.ScriptedTestBackendType}, inferencesetup.SourceUser)
	require.NoError(t, err)
	names, err = tool.GetToolsForToolsByName(ctx, searchtool.ToolsProviderName)
	require.NoError(t, err)
	require.Len(t, names, 1)
	require.NoFileExists(t, path+".index.db", "setup and tool discovery must perform no indexing")
	hits, err := s.Query(ctx, "model-supplied-workspace", "trial", 5)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	require.Equal(t, "pilot.md", hits[0].Path)
	// Some editors preserve both size and mtime. A citation read must catch
	// that change and repair the index within the same call.
	original, err := os.Stat(filepath.Join(root, "pilot.md"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "pilot.md"), []byte("altered! trial"), 0600))
	require.NoError(t, os.Chtimes(filepath.Join(root, "pilot.md"), original.ModTime(), original.ModTime()))
	hits, err = s.Query(ctx, "", "trial", 5)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	require.Contains(t, hits[0].Text, "altered!")
	require.False(t, hits[0].Stale)
	require.NoError(t, os.Rename(filepath.Join(root, "pilot.md"), filepath.Join(root, "renamed.md")))
	require.NoError(t, os.WriteFile(filepath.Join(root, "renamed.md"), []byte("revised trial"), 0600))
	hits, err = s.Query(ctx, "", "trial", 5)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	require.Equal(t, "renamed.md", hits[0].Path)
	require.Contains(t, hits[0].Text, "revised")
	require.NoError(t, os.Remove(filepath.Join(root, "renamed.md")))
	_, err = s.Query(ctx, "", "trial", 5)
	require.ErrorIs(t, err, workspaceindex.ErrIndexEmpty)
	require.NoError(t, setup.SetRoleEnabled(ctx, inferencesetup.RoleEmbedding, false))
	names, err = tool.GetToolsForToolsByName(ctx, searchtool.ToolsProviderName)
	require.NoError(t, err)
	require.Empty(t, names)
	_, err = s.Query(ctx, "", "trial", 5)
	require.ErrorIs(t, err, inferencesetup.ErrRoleDisabled)
}
