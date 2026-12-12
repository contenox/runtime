package localaiapi

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/aws/smithy-go"

	"github.com/contenox/runtime/runtime/inferencesetup"
	"github.com/stretchr/testify/require"
)

func TestSearchChoicesOnlyOfferCurrentEmbeddingModels(t *testing.T) {
	cfg := inferencesetup.Configuration{
		Providers: []inferencesetup.ProviderConnection{
			{Selector: "local", Name: "On device", State: "available", DiscoveryState: "available"},
			{Selector: "remote", Name: "AWS", State: "available", DiscoveryState: "available"},
			{Selector: "failed", State: "needs-attention", DiscoveryState: "failed"},
			{Selector: "stale", State: "available", DiscoveryState: "stale"},
		},
		Models: []inferencesetup.AvailableModel{
			{Provider: "local", Name: "multilingual", Embed: true},
			{Provider: "remote", Name: "titan", Embed: true},
			{Provider: "remote", Name: "nova", Chat: true},
			{Provider: "failed", Name: "cached", Embed: true},
			{Provider: "stale", Name: "old", Embed: true},
			{Provider: "removed", Name: "orphan", Embed: true},
		},
	}
	require.Equal(t, []searchChoice{
		{Provider: "local", Label: "On device", Model: "multilingual"},
		{Provider: "remote", Label: "AWS", Model: "titan"},
	}, searchChoices(cfg))
}

func TestSetupExplainsExpiredAWSCredentials(t *testing.T) {
	for _, code := range []string{"ExpiredToken", "ExpiredTokenException"} {
		w := httptest.NewRecorder()
		fail(w, 422, fmt.Errorf("model verification: %w", &smithy.GenericAPIError{Code: code, Message: "expired"}))
		var body map[string]string
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Equal(t, "aws_credentials_expired", body["code"])
		require.Contains(t, body["message"], "Renew your AWS login")
		require.Equal(t, 422, w.Code)
	}
}
