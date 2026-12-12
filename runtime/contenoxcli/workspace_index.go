package contenoxcli

import (
	"context"
	"errors"
	"fmt"

	"github.com/contenox/runtime/runtime/inferencesetup"
	"github.com/contenox/runtime/runtime/ollamatokenizer"
	"github.com/contenox/runtime/runtime/runtimetypes"
	"github.com/contenox/runtime/runtime/workspaceindex"
)

func newWorkspaceIndex(store runtimetypes.Store, setup *inferencesetup.Service) (workspaceindex.Service, error) {
	return workspaceindex.NewRouted(store, ollamatokenizer.NewEstimateTokenizer(), func(ctx context.Context) (workspaceindex.EmbeddingRoute, error) {
		verified, err := setup.VerifiedRole(ctx, inferencesetup.RoleEmbedding)
		if errors.Is(err, inferencesetup.ErrRoleDisabled) {
			return workspaceindex.EmbeddingRoute{}, fmt.Errorf("%w: turn it on with `contenox-runtime role on %s` once an embedding model is set", workspaceindex.ErrEmbeddingDisabled, inferencesetup.RoleEmbedding)
		}
		if errors.Is(err, inferencesetup.ErrSetupIncomplete) {
			return workspaceindex.EmbeddingRoute{}, fmt.Errorf("%w: %w", workspaceindex.ErrEmbeddingNotConfigured, err)
		}
		if err != nil {
			return workspaceindex.EmbeddingRoute{}, err
		}
		identity := verified.Verification.RetrievalIdentity
		if identity == "" {
			identity = verified.Verification.Fingerprint
		}
		return workspaceindex.EmbeddingRoute{
			// Bump the passage format when segmentation or extraction changes.
			Fingerprint: "workspace-passages-v2:" + identity,
			Revision:    verified.Revision,
			Provider:    verified.Provider,
			Model:       verified.Model,
			Dimension:   verified.Verification.Dimension,
			Embedder:    setup,
		}, nil
	})
}
