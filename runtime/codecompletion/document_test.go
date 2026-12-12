package codecompletion_test

import (
	"testing"

	"github.com/contenox/runtime/runtime/codecompletion"
	"github.com/contenox/runtime/runtime/taskengine"
	"github.com/stretchr/testify/require"
)

func TestDocumentProseKeepsCodeVerificationInstructions(t *testing.T) {
	agent := &recordingPrompter{output: " die Ergebnisse teilen."}
	chain := &taskengine.TaskChainDefinition{Tasks: []taskengine.TaskDefinition{{ID: "fim_complete", SystemInstruction: "code only"}}}
	s, err := codecompletion.New(agent, chain, refusingNative{})
	require.NoError(t, err)
	r := codecompletion.Request{Mode: "instruct", Provider: "provider", Model: "model", Prefix: "Morgen werden wir", Suffix: "\n\nTagesordnung", Prose: true, MaxTokens: 48, TemplateVars: map[string]string{}}
	text, err := s.Complete(t.Context(), r)
	require.NoError(t, err)
	require.Equal(t, agent.output, text)
	require.Contains(t, agent.request.Input, r.Prefix)
	require.Contains(t, agent.request.Input, r.Suffix)
	require.Contains(t, agent.request.Chain.Tasks[0].SystemInstruction, "author's language")
	require.Equal(t, "code only", chain.Tasks[0].SystemInstruction)
	prompt := &recordingPromptExecutor{}
	direct, err := codecompletion.NewPromptOnly(prompt, refusingNative{})
	require.NoError(t, err)
	r.Mode = "prompt"
	_, err = direct.Complete(t.Context(), r)
	require.NoError(t, err)
	require.Contains(t, prompt.system, "author's language")
	require.Contains(t, prompt.prompt, r.Suffix)
	require.Equal(t, 48, prompt.maxTokens)
}
