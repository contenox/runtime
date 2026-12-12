package localaiapi

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/abadojack/whatlanggo"
	"github.com/contenox/runtime/runtime/inferencesetup"
	"github.com/contenox/runtime/runtime/modelrepo"
	"github.com/stretchr/testify/require"
)

func TestWritingDestinationPinsConfiguredChatConnection(t *testing.T) {
	cfg := inferencesetup.Configuration{
		Roles:     []inferencesetup.RoleStatus{{Assignment: inferencesetup.Assignment{Role: inferencesetup.RoleChat, Model: "mini"}, ConnectionID: "one", Revision: "role"}},
		Providers: []inferencesetup.ProviderConnection{{ID: "one", Selector: "connection:one", Name: "My local model", Type: "modeld", URL: "local", State: "available", DiscoveryState: "available", Revision: "generation"}},
		Models:    []inferencesetup.AvailableModel{{Provider: "connection:one", Name: "mini", Chat: true}},
	}
	require.Equal(t, &writingRoute{"connection:one", "My local model", "mini", true, "role.generation"}, writingDestination(cfg))
	cfg.Models[0].Provider = "connection:other"
	require.Nil(t, writingDestination(cfg))
	cfg.Models[0].Provider = "connection:one"
	cfg.Providers[0].DiscoveryState = "stale"
	require.Nil(t, writingDestination(cfg))
}
func TestReviewedTextPreservesBoundariesAndRejectsIncompleteEdits(t *testing.T) {
	res := modelrepo.ChatResult{Message: modelrepo.Message{Content: `{"replacement":"Die Unterlagen sind fertig."}`}, FinishReason: "end_turn"}
	out, err := reviewedText("\n  Die Unterlagen ist fertig.\t", whatlanggo.Info{}, res)
	require.NoError(t, err)
	require.Equal(t, "\n  Die Unterlagen sind fertig.\t", out)
	res.FinishReason = "length"
	_, err = reviewedText("text", whatlanggo.Info{}, res)
	require.Error(t, err)
	res.FinishReason = "stop"
	for _, answer := range []string{"I cannot edit this", `{"replacement":""}`, `{"replacement":"unfinished`} {
		res.Message.Content = answer
		_, err = reviewedText("text", whatlanggo.Info{}, res)
		require.Error(t, err)
	}

}

func TestRewriteRejectsInvalidSelectionBeforeInference(t *testing.T) {
	for _, tc := range []struct{ action, text, revision string }{
		{"grammar", " ", "current"}, {"grammar", "draft", ""},
		{"summarize", "draft", "current"}, {"phrasing", strings.Repeat("ü", 6001), "current"},
	} {
		body, err := json.Marshal(map[string]string{"action": tc.action, "text": tc.text, "revision": tc.revision})
		require.NoError(t, err)
		w := httptest.NewRecorder()
		new(handler).rewriteSelection(w, httptest.NewRequest("POST", "/editor/rewrite", strings.NewReader(string(body))))
		require.Equal(t, 400, w.Code)
	}
}

func TestReviewedTextRefusesToolCallsAndRefusals(t *testing.T) {
	result := modelrepo.ChatResult{Refusal: "declined", Message: modelrepo.Message{Content: `{"replacement":"an edit"}`}}
	_, err := reviewedText("original", whatlanggo.Info{}, result)
	require.Error(t, err)
	result.Refusal = ""
	result.Message.ToolCalls = []modelrepo.ToolCall{{}}
	_, err = reviewedText("original", whatlanggo.Info{}, result)
	require.Error(t, err)
}

func TestReviewedTextChecksThePassageLanguage(t *testing.T) {
	source := "Aufgrund der Tatsache, dass der Raum geschlossen ist, treffen wir uns am Freitag online."
	language := whatlanggo.Detect(source)
	require.Contains(t, writingPrompt("phrasing", language), "auf Deutsch")
	_, err := reviewedText(source, language, modelrepo.ChatResult{Message: modelrepo.Message{Content: `{"replacement":"Because the room is closed, we will meet online on Friday."}`}})
	require.Error(t, err)
}
