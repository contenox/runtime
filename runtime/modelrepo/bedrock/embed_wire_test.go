package bedrock_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/contenox/runtime/runtime/modelrepo"
	"github.com/contenox/runtime/runtime/modelrepo/bedrock"
	"github.com/stretchr/testify/require"
)

func TestBedrockEmbedsWithTheSelectedIDAndRetrievalPurpose(t *testing.T) {
	for _, tc := range []struct {
		id                string
		purpose           modelrepo.EmbeddingPurpose
		request, response string
	}{
		{"amazon.titan-embed-text-v1", modelrepo.EmbeddingQuery, `{"inputText":"passage"}`, `{"embedding":[1,2]}`},
		{"amazon.nova-2-multimodal-embeddings-v1:0", modelrepo.EmbeddingDocument, `{"taskType":"SINGLE_EMBEDDING","singleEmbeddingParams":{"embeddingPurpose":"GENERIC_INDEX","text":{"truncationMode":"NONE","value":"passage"}}}`, `{"embeddings":[{"embeddingType":"TEXT","embedding":[1,2]}]}`},
		{"us.amazon.nova-2-multimodal-embeddings-v1:0", modelrepo.EmbeddingQuery, `{"taskType":"SINGLE_EMBEDDING","singleEmbeddingParams":{"embeddingPurpose":"TEXT_RETRIEVAL","text":{"truncationMode":"NONE","value":"passage"}}}`, `{"embeddings":[{"embeddingType":"TEXT","embedding":[1,2]}]}`},
		{"cohere.embed-multilingual-v3", modelrepo.EmbeddingDocument, `{"input_type":"search_document","texts":["passage"],"truncate":"NONE"}`, `{"embeddings":[[1,2]]}`},
		{"global.cohere.embed-v4", modelrepo.EmbeddingQuery, `{"input_type":"search_query","texts":["passage"],"truncate":"NONE"}`, `{"embeddings":[[1,2]]}`},
	} {
		t.Run(tc.id, func(t *testing.T) {
			transport := &wireTransport{handler: func(req *http.Request, body []byte) *http.Response {
				require.Equal(t, "/model/"+tc.id+"/invoke", req.URL.Path)
				require.JSONEq(t, tc.request, string(body))
				return jsonResponse(req, 200, tc.response)
			}}
			provider := bedrock.NewBedrockProvider("us-east-1", staticCredentials, tc.id, modelrepo.CapabilityConfig{CanEmbed: true}, &http.Client{Transport: transport}, nil)
			client, err := provider.GetEmbedConnection(context.Background(), "")
			require.NoError(t, err)
			vector, err := client.Embed(modelrepo.WithEmbeddingPurpose(context.Background(), tc.purpose), "passage")
			require.NoError(t, err)
			require.Equal(t, []float64{1, 2}, vector)
		})
	}
}
