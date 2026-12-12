package bedrock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/contenox/runtime/runtime/modelrepo"
)

type bedrockEmbedClient struct{ bedrockClient }

// The catalog supplies the invocable ID and modalities. InvokeModel uses a
// vendor-specific JSON format, which is independent of the model revision.
type embeddingFormat int

const (
	titanEmbedding embeddingFormat = iota + 1
	novaEmbedding
	cohereEmbedding
)

func embeddingFormatFor(model string) (embeddingFormat, error) {
	id := bedrockBaseModelID(model)
	switch {
	case strings.HasPrefix(id, "amazon.titan-embed-"):
		return titanEmbedding, nil
	case strings.HasPrefix(id, "amazon.nova-") && strings.Contains(id, "embed"):
		return novaEmbedding, nil
	case strings.HasPrefix(id, "cohere.embed-"):
		return cohereEmbedding, nil
	default:
		return 0, fmt.Errorf("Bedrock advertises text embeddings for %s, but Contenox does not support its InvokeModel request format", model)
	}
}

func (f embeddingFormat) request(text string, purpose modelrepo.EmbeddingPurpose) ([]byte, error) {
	if purpose != modelrepo.EmbeddingQuery && purpose != modelrepo.EmbeddingDocument {
		return nil, fmt.Errorf("unknown embedding purpose %q", purpose)
	}
	switch f {
	case titanEmbedding:
		return json.Marshal(map[string]string{"inputText": text})
	case novaEmbedding:
		kind := "GENERIC_INDEX"
		if purpose == modelrepo.EmbeddingQuery {
			kind = "TEXT_RETRIEVAL"
		}
		return json.Marshal(map[string]any{"taskType": "SINGLE_EMBEDDING", "singleEmbeddingParams": map[string]any{
			"embeddingPurpose": kind, "text": map[string]string{"truncationMode": "NONE", "value": text},
		}})
	case cohereEmbedding:
		kind := "search_document"
		if purpose == modelrepo.EmbeddingQuery {
			kind = "search_query"
		}
		return json.Marshal(map[string]any{"input_type": kind, "texts": []string{text}, "truncate": "NONE"})
	}
	return nil, errors.New("unsupported Bedrock embedding format")
}

func (f embeddingFormat) vector(body []byte) ([]float64, error) {
	var vector []float64
	switch f {
	case titanEmbedding:
		var r struct{ Embedding []float64 }
		if err := json.Unmarshal(body, &r); err != nil {
			return nil, err
		}
		vector = r.Embedding
	case novaEmbedding:
		var r struct {
			Embeddings []struct {
				Embedding     []float64
				EmbeddingType string
			}
		}
		if err := json.Unmarshal(body, &r); err != nil {
			return nil, err
		}
		if len(r.Embeddings) == 1 && r.Embeddings[0].EmbeddingType == "TEXT" {
			vector = r.Embeddings[0].Embedding
		}
	case cohereEmbedding:
		var r struct{ Embeddings [][]float64 }
		if err := json.Unmarshal(body, &r); err != nil {
			return nil, err
		}
		if len(r.Embeddings) == 1 {
			vector = r.Embeddings[0]
		}
	}
	if len(vector) == 0 {
		return nil, errors.New("Bedrock returned no vector for the requested text")
	}
	return vector, nil
}

func (c bedrockEmbedClient) Embed(ctx context.Context, text string) ([]float64, error) {
	format, err := embeddingFormatFor(c.model.name)
	if err != nil {
		return nil, err
	}
	body, err := format.request(text, modelrepo.EmbeddingPurposeFromContext(ctx))
	if err != nil {
		return nil, err
	}
	ctx, cancel := modelrepo.NonStreamingContext(ctx)
	defer cancel()
	out, err := c.api.InvokeModel(ctx, &bedrockruntime.InvokeModelInput{ModelId: aws.String(c.model.name), ContentType: aws.String("application/json"), Body: body})
	if err != nil {
		return nil, c.classify(err)
	}
	vector, err := format.vector(out.Body)
	if err == nil {
		c.succeeded()
	}
	return vector, err
}
