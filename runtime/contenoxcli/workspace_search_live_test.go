package contenoxcli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/contenox/runtime/libbus"
	"github.com/contenox/runtime/libtracker"
	"github.com/contenox/runtime/runtime/agentdecl"
	"github.com/contenox/runtime/runtime/inferencesetup"
	"github.com/contenox/runtime/runtime/runtimestate"
	"github.com/contenox/runtime/runtime/runtimetypes"
	"github.com/stretchr/testify/require"
)

// Explicit opt-in because this test invokes billable models. Only the two
// temporary fixture files are available to the model's single granted tool.
func TestLive_WorkspaceSearchBedrock(t *testing.T) {
	if os.Getenv("CONTENOX_TEST_RAG_BEDROCK") != "1" {
		t.Skip("set CONTENOX_TEST_RAG_BEDROCK=1 to run live Nova/Titan inference")
	}
	ctx := context.Background()
	root := t.TempDir()
	t.Chdir(root)
	profile := t.TempDir()
	dbPath := filepath.Join(profile, "runtime.db")
	db, err := OpenDBAt(ctx, dbPath)
	require.NoError(t, err)
	defer db.Close()
	store := runtimetypes.New(db.WithoutTransaction())
	require.NoError(t, store.CreateBackend(ctx, &runtimetypes.Backend{ID: "aws-fixture", Name: "aws", Type: "bedrock", BaseURL: "us-east-1"}))
	bus := libbus.NewSQLite(db.WithoutTransaction())
	defer bus.Close()
	tracker := libtracker.NoopTracker{}
	state, err := runtimestate.New(ctx, db, bus, runtimestate.WithAutoDiscoverModels(), runtimestate.WithTracker(tracker))
	require.NoError(t, err)
	require.NoError(t, state.RunBackendCycle(ctx))
	setup, err := inferencesetup.New(db, state, bus, inferencesetup.RuntimeModelFactory{DB: db, State: state, Bus: bus, Tracker: tracker})
	require.NoError(t, err)
	embedModel := os.Getenv("CONTENOX_TEST_BEDROCK_EMBED_MODEL")
	if embedModel == "" {
		embedModel = "amazon.titan-embed-text-v2:0"
	}
	_, err = setup.Assign(ctx, inferencesetup.Assignment{Role: inferencesetup.RoleEmbedding, Provider: "bedrock", Model: embedModel}, inferencesetup.SourceUser)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".contenox"), 0750))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".contenox", "index.include"), []byte("*.record"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "meeting.record"), []byte("# Launch minutes\nThe field pilot's approved identifier is KESTREL-3947.\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\nfunc main() {}\n"), 0600))
	cfg, err := agentdecl.Shipped()
	require.NoError(t, err)
	ir, err := agentdecl.Parse("agent.md", []byte("---\nname: rag\ndescription: Retrieve workspace evidence\ntools: native-workspace.workspace_search\n---\nUse workspace search to answer the question. Cite path and line range from the tool."), cfg)
	require.NoError(t, err)
	chain, err := agentdecl.EmitChain(ir, cfg)
	require.NoError(t, err)
	raw, err := json.Marshal(chain)
	require.NoError(t, err)
	chainPath := filepath.Join(profile, "rag.json")
	require.NoError(t, os.WriteFile(chainPath, raw, 0600))
	opts := chatOpts{EffectiveDB: dbPath, ContenoxDir: profile, EffectiveChain: chainPath, EffectiveLocalExecAllowedDir: root, EffectiveDefaultModel: "us.amazon.nova-2-lite-v1:0", EffectiveDefaultProvider: "bedrock", EffectiveThink: "off", EffectiveMaxTokens: "512", EffectiveRaw: true, InputFlagPassed: true, InputValue: "What designation did we approve for the trial rollout? Search the workspace and cite the source."}
	ask := func(want string) {
		t.Helper()
		var out, diagnostics bytes.Buffer
		err := execChat(ctx, db, opts, &out, &diagnostics)
		require.NoError(t, err, diagnostics.String())
		var history struct {
			Messages []struct{ Role, Content string }
		}
		require.NoError(t, json.Unmarshal(out.Bytes(), &history), out.String())
		var toolResult, answer string
		for _, m := range history.Messages {
			switch m.Role {
			case "tool":
				toolResult = m.Content
			case "assistant":
				answer = m.Content
			}
		}
		require.Contains(t, toolResult, "meeting.record", out.String())
		require.Contains(t, toolResult, want)
		require.Contains(t, answer, want)
		require.Contains(t, answer, "meeting.record")
		t.Logf("Nova tool result: %s\nNova answer: %s", toolResult, answer)
	}
	ask("KESTREL-3947")
	require.NoError(t, os.WriteFile(filepath.Join(root, "meeting.record"), []byte("# Revised minutes\nThe field pilot's new identifier is IBIS-6208.\n"), 0600))
	opts.InputValue = "The minutes were revised. Use workspace search again and cite the current pilot identifier."
	ask("IBIS-6208")
}
