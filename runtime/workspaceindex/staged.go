package workspaceindex

import (
	"context"
	"errors"

	"github.com/contenox/runtime/libdbexec"
	"github.com/contenox/runtime/runtime/runtimetypes"
)

type stagedStore struct {
	Store
	previous string
	observed bool
	created  string
}

func (s *stagedStore) GetActiveWorkspaceIndexConfig(ctx context.Context, workspaceID string) (*runtimetypes.WorkspaceIndexConfig, error) {
	active, err := s.Store.GetActiveWorkspaceIndexConfig(ctx, workspaceID)
	if !s.observed && (err == nil || errors.Is(err, libdbexec.ErrNotFound)) {
		s.observed = true
		if active != nil {
			s.previous = active.ID
		}
	}
	return active, err
}

func (s *stagedStore) CreateWorkspaceIndexConfig(ctx context.Context, cfg *runtimetypes.WorkspaceIndexConfig) error {
	if !s.observed || s.created != "" {
		return errors.New("index generation requires one observed predecessor")
	}
	if err := s.Store.StageWorkspaceIndexConfig(ctx, cfg); err != nil {
		return err
	}
	s.created = cfg.ID
	return nil
}
