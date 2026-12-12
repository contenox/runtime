package inferencesetup

import (
	"context"
	"errors"

	"github.com/contenox/runtime/runtime/modelregistry"
	"github.com/contenox/runtime/runtime/runtimestate"
)

// Credentials, display names and worker scheduling require valid verification,
// but do not change the embedding space or invalidate previously stored vectors.
func (s *Service) retrievalIdentity(ctx context.Context, route Assignment) (string, error) {
	for _, backend := range s.state.Get(ctx) {
		if !runtimestate.MatchesBackend(route.Provider, backend.Backend) {
			continue
		}
		for _, model := range backend.PulledModels {
			name := model.Model
			if name == "" {
				name = model.Name
			}
			if name != route.Model {
				continue
			}
			var contract modelregistry.EmbeddingProfile
			if backend.Backend.Type == "modeld" || backend.Backend.Type == "local" {
				desc, err := modelregistry.NewCurated().Resolve(ctx, name)
				if err != nil && !errors.Is(err, modelregistry.ErrNotFound) {
					return "", err
				}
				if err == nil {
					contract = desc.Embedding
				}
			}
			return digestRevision([]any{"retrieval-v1", backend.Backend.Type, backend.Backend.BaseURL, name, model.Digest, model.NativeBackend, contract})
		}
	}
	return "", errors.New("embedding model disappeared during verification")
}
