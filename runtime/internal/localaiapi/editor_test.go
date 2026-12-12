package localaiapi

import (
	"github.com/stretchr/testify/require"
	"testing"

	"github.com/contenox/runtime/runtime/inferencesetup"
)

func TestDocumentInsertionPreservesSurroundingText(t *testing.T) {
	for _, tc := range []struct {
		name, reply, suffix, want string
		prose                     bool
	}{
		{"echoed paragraph", " book a room.\n\nNext meeting: Friday.", "\n\nNext meeting: Friday.\n", " book a room.", true},
		{"mid-line prose", " discuss it on Friday.", " on Friday.", " discuss it", true},
		{"before a word", "discuss it Friday.", "Friday.", "discuss it ", true},
		{"internal punctuation", "value.indexOf(\";\")", ";", "value.indexOf(\";\")", false},
		{"one prose line", "gather feedback.\r\nAnother idea.", "", "gather feedback.", true},
		{"code can span lines", "value;\n  log(value);\n}", "\n}", "value;\n  log(value);", false},
		{"code indentation", "  value;", "", "  value;", false},
	} {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, tc.want, documentInsertion(tc.reply, "", tc.suffix, tc.prose)) })
	}
}

func TestDocumentInsertionDropsAnEchoedSentenceOpening(t *testing.T) {
	require.Equal(t, "finalize the budget.", documentInsertion("At the meeting we agreed to finalize the budget.", "# Minutes\n\nAt the meeting we agreed to ", "\n\nNext agenda item.", true))
	require.Equal(t, " finalize the budget.", documentInsertion("We will finalize the budget.", "We will", "", true))
}

func TestEditorChoicesRequireAnAvailableExecutableOperation(t *testing.T) {
	providers := []inferencesetup.ProviderConnection{
		{Selector: "remote", Name: "Remote", Type: "mistral", State: "available", DiscoveryState: "available"},
		{Selector: "stale", Type: "bedrock", State: "available", DiscoveryState: "stale"},
		{Selector: "local", Type: "modeld", State: "available", DiscoveryState: "available"},
	}
	models := []inferencesetup.AvailableModel{
		{Provider: "remote", Name: "native", CompletionMode: "fim", FIMFormat: "mistral-fim", Autocomplete: true},
		{Provider: "remote", Name: "prompt", Prompt: true},
		{Provider: "remote", Name: "chat", Chat: true},
		{Provider: "local", Name: "declared", Chat: true, CompletionMode: "instruct"},
		{Provider: "remote", Name: "embedding", Embed: true},
		{Provider: "remote", Name: "missing-adapter", CompletionMode: "fim", FIMFormat: "mistral-fim", Chat: true},
		{Provider: "remote", Name: "unknown-format", CompletionMode: "fim", FIMFormat: "invalid", Autocomplete: true},
		{Provider: "remote", Name: "invalid-prompt", CompletionMode: "prompt", Chat: true},
		{Provider: "remote", Name: "unknown-mode", CompletionMode: "unknown", Chat: true},
		{Provider: "local", Name: "chat-only", Chat: true},
		{Provider: "stale", Name: "old", Chat: true},
		{Provider: "removed", Name: "no-connection", Chat: true},
	}
	choices := editorChoices(inferencesetup.Configuration{Providers: providers, Models: models})
	require.Len(t, choices, 4)
	for i, mode := range []string{"fim", "prompt", "instruct", "instruct"} {
		require.Equal(t, models[i].Name, choices[i].Model)
		require.Equal(t, mode, choices[i].Mode)
		require.Equal(t, i == 1 || i == 2, choices[i].Declare)
	}
}
