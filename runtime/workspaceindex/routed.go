package workspaceindex

import (
	"context"
	"errors"
	"fmt"

	"github.com/contenox/runtime/libdbexec"
)

// EmbeddingRoute binds an index generation to verified model execution and a configuration revision.
type EmbeddingRoute struct {
	Fingerprint string
	Revision    string
	Provider    string
	Model       string
	Dimension   int
	Embedder    Embedder
}

// EmbeddingRouteResolver resolves the current verified embedding assignment.
type EmbeddingRouteResolver func(context.Context) (EmbeddingRoute, error)

type routedService struct {
	store   Store
	tokens  TokenCounter
	resolve EmbeddingRouteResolver
}

// NewRouted builds an index service that resolves the persisted embedding role for every operation.
func NewRouted(store Store, tokens TokenCounter, resolve EmbeddingRouteResolver) (Service, error) {
	if store == nil {
		return nil, errors.New("workspace index store is required")
	}
	if tokens == nil {
		return nil, errors.New("workspace index token counter is required")
	}
	if resolve == nil {
		return nil, errors.New("workspace index embedding route resolver is required")
	}
	return &routedService{store: store, tokens: tokens, resolve: resolve}, nil
}

func (s *routedService) current(ctx context.Context) (Service, error) {
	route, err := s.resolve(ctx)
	if err != nil {
		return nil, err
	}
	return s.forRoute(s.store, route)
}

func (s *routedService) forRoute(store Store, route EmbeddingRoute) (Service, error) {
	if route.Provider == "" || route.Model == "" || route.Fingerprint == "" || route.Revision == "" || route.Dimension <= 0 || route.Embedder == nil {
		return nil, ErrEmbeddingNotConfigured
	}
	return New(store, guardedEmbedder{route: route, resolve: s.resolve}, s.tokens, Config{
		EmbedModel: route.Model, EmbedProvider: route.Provider, EmbeddingFingerprint: route.Fingerprint, Dimension: route.Dimension,
	})
}

type guardedEmbedder struct {
	route   EmbeddingRoute
	resolve EmbeddingRouteResolver
}

func (e guardedEmbedder) check(ctx context.Context) (EmbeddingRoute, error) {
	current, err := e.resolve(ctx)
	if err != nil {
		return EmbeddingRoute{}, err
	}
	if current.Provider != e.route.Provider || current.Model != e.route.Model || current.Fingerprint != e.route.Fingerprint || current.Revision != e.route.Revision || current.Dimension != e.route.Dimension {
		return EmbeddingRoute{}, ErrEmbeddingRouteChanged
	}
	if current.Embedder == nil {
		return EmbeddingRoute{}, ErrEmbeddingNotConfigured
	}
	return current, nil
}

func (e guardedEmbedder) Embed(ctx context.Context, text string) ([]float32, error) {
	current, err := e.check(ctx)
	if err != nil {
		return nil, err
	}
	vector, err := current.Embedder.Embed(ctx, text)
	if err != nil {
		return nil, err
	}
	if _, err := e.check(ctx); err != nil {
		return nil, err
	}
	return vector, nil
}

func (s *routedService) Plan(ctx context.Context, root string, opts BuildOptions) (*BuildPlan, error) {
	current, err := s.current(ctx)
	if err != nil {
		return nil, err
	}
	return current.Plan(ctx, root, opts)
}

func (s *routedService) Build(ctx context.Context, root string, opts BuildOptions) (report *BuildReport, err error) {
	route, err := s.resolve(ctx)
	if err != nil {
		return nil, err
	}
	staging := &stagedStore{Store: s.store}
	current, err := s.forRoute(staging, route)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil && staging.created != "" {
			err = errors.Join(err, s.store.DeleteWorkspaceIndexConfig(context.WithoutCancel(ctx), staging.created))
		}
	}()
	var done Progress
	progress := opts.Progress
	opts.Progress = func(update Progress) {
		if update.Phase == PhaseDone {
			done = update
		} else {
			emit(progress, update)
		}
	}
	report, err = current.Build(ctx, root, opts)
	if err != nil {
		return nil, err
	}
	if _, err = (guardedEmbedder{route: route, resolve: s.resolve}).check(ctx); err != nil {
		return nil, err
	}
	if staging.created != "" {
		if err = s.store.ActivateWorkspaceIndexConfig(ctx, staging.created, staging.previous); err != nil {
			return nil, err
		}
	}
	emit(progress, done)
	return report, nil
}

func (s *routedService) Query(ctx context.Context, workspaceID string, question string, topK int) ([]Hit, error) {
	current, err := s.current(ctx)
	if err != nil {
		return nil, err
	}
	return current.Query(ctx, workspaceID, question, topK)
}

func (s *routedService) Status(ctx context.Context, workspaceID string) (*Status, error) {
	if _, err := s.store.GetActiveWorkspaceIndexConfig(ctx, workspaceID); err != nil {
		if errors.Is(err, libdbexec.ErrNotFound) {
			return nil, fmt.Errorf("%w (workspace %s)", ErrNoIndex, workspaceID)
		}
		return nil, err
	}
	current, err := s.current(ctx)
	if err != nil {
		return nil, err
	}
	return current.Status(ctx, workspaceID)
}
