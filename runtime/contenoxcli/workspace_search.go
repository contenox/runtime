package contenoxcli

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/contenox/runtime/libdbexec"
	"github.com/contenox/runtime/runtime/clikv"
	"github.com/contenox/runtime/runtime/enginesvc"
	"github.com/contenox/runtime/runtime/hitlservice"
	"github.com/contenox/runtime/runtime/inferencesetup"
	"github.com/contenox/runtime/runtime/llmrepo"
	"github.com/contenox/runtime/runtime/modelrepo/modeldconn"
	"github.com/contenox/runtime/runtime/runtimetypes"
	"github.com/contenox/runtime/runtime/searchtool"
	"github.com/contenox/runtime/runtime/taskengine"
	"github.com/contenox/runtime/runtime/vfs"
	"github.com/contenox/runtime/runtime/workspaceindex"
)

// The role and connection settings always come from the runtime profile. The
// derived index has its own database so a long rebuild never locks that profile.
type workspaceSearch struct {
	taskengine.ToolsRepo
	profile      libdbexec.DBManager
	profilePath  string
	root         func(context.Context) (string, error)
	engine       func() *enginesvc.Engine
	policy       hitlservice.PolicyEvaluator
	cache        workspaceindex.FileCache
	mu           sync.Mutex
	indexDB      libdbexec.DBManager
	sqliteWriter chan struct{}
}

type searchModelFactory struct{ models llmrepo.ModelRepo }

func (f searchModelFactory) Models(context.Context) (llmrepo.ModelRepo, func(), error) {
	return f.models, func() {}, nil
}

func registerWorkspaceSearch(tools map[string]taskengine.ToolsRepo, profile libdbexec.DBManager, path string, root func(context.Context) (string, error), engine func() *enginesvc.Engine) *workspaceSearch {
	s := &workspaceSearch{profile: profile, profilePath: path, root: root, engine: engine, sqliteWriter: make(chan struct{}, 1)}
	s.ToolsRepo = searchtool.NewTools(s, "")
	tools[searchtool.ToolsProviderName] = s
	return s
}

func (s *workspaceSearch) setup(ctx context.Context) (*inferencesetup.Service, error) {
	engine := s.engine()
	if engine == nil {
		return nil, workspaceindex.ErrEmbeddingNotConfigured
	}
	var model string
	err := runtimetypes.New(s.profile.WithoutTransaction()).GetKV(ctx, clikv.Prefix+"default-embedding-model", &model)
	if errors.Is(err, libdbexec.ErrNotFound) || (err == nil && model == "") {
		return nil, workspaceindex.ErrEmbeddingNotConfigured
	}
	if err != nil {
		return nil, err
	}
	return inferencesetup.New(s.profile, engine.State, engine.Bus, searchModelFactory{engine.Models})
}

func (s *workspaceSearch) GetToolsForToolsByName(ctx context.Context, name string) ([]taskengine.Tool, error) {
	setup, err := s.setup(ctx)
	if err == nil {
		_, err = setup.VerifiedRole(ctx, inferencesetup.RoleEmbedding)
	}
	if errors.Is(err, workspaceindex.ErrEmbeddingNotConfigured) || errors.Is(err, inferencesetup.ErrSetupIncomplete) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.ToolsRepo.GetToolsForToolsByName(ctx, name)
}

func (s *workspaceSearch) Query(ctx context.Context, _ string, question string, topK int) ([]workspaceindex.Hit, error) {
	if strings.TrimSpace(question) == "" {
		return nil, workspaceindex.ErrEmptyQuestion
	}
	setup, err := s.setup(ctx)
	if err != nil {
		return nil, err
	}
	if _, err = setup.VerifiedRole(ctx, inferencesetup.RoleEmbedding); err != nil {
		return nil, err
	}
	ctx = modeldconn.WithWorkers(ctx, s.engine().Workers)
	root, err := s.root(ctx)
	if err != nil {
		return nil, err
	}
	root, err = vfs.ResolveRoot(root)
	if err != nil {
		return nil, err
	}
	if _, err = vfs.Contain(root, root); err != nil {
		return nil, err
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("workspace is not a directory: %s", root)
	}
	host, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(host+"\x00"+s.profilePath+"\x00"+root)))
	indexDB, err := s.database(ctx)
	if err != nil {
		return nil, err
	}
	opts := workspaceindex.BuildOptions{WorkspaceID: id, Cache: &s.cache}
	if s.policy != nil {
		opts.AllowFile = func(ctx context.Context, path string) (bool, error) {
			v, err := s.policy.Evaluate(ctx, "local_fs", "read_file", map[string]any{"path": path})
			return v.Action == hitlservice.ActionAllow, err
		}
		ctx = workspaceindex.WithReadPolicy(ctx, opts.AllowFile)
	}
	for attempt := 0; ; attempt++ {
		if err := s.reconcileWorkspace(ctx, indexDB, setup, root, opts); err != nil {
			return nil, err
		}
		hits, err := readWorkspaceHits(ctx, indexDB, setup, id, question, topK)
		if err != nil || attempt == 1 {
			return hits, err
		}
		stale := false
		for _, hit := range hits {
			if hit.Stale {
				s.cache.Invalidate(filepath.Join(root, filepath.FromSlash(hit.Path)))
				stale = true
			}
		}
		if !stale {
			return hits, nil
		}
	}
}

func readWorkspaceHits(ctx context.Context, db libdbexec.DBManager, setup *inferencesetup.Service, id, question string, topK int) ([]workspaceindex.Hit, error) {
	options := sql.TxOptions{ReadOnly: true}
	if db.WithoutTransaction().DriverName() == "postgres" {
		options.Isolation = sql.LevelRepeatableRead
	}
	tx, _, release, err := db.WithTransactionOptions(ctx, &options)
	if err != nil {
		return nil, err
	}
	defer release()
	index, err := newWorkspaceIndex(runtimetypes.New(tx), setup)
	if err != nil {
		return nil, err
	}
	return index.Query(ctx, id, question, topK)
}

func (s *workspaceSearch) reconcileWorkspace(ctx context.Context, indexDB libdbexec.DBManager, setup *inferencesetup.Service, root string, opts workspaceindex.BuildOptions) error {
	// A second local session can arrive during a long first build. Wait with
	// cancellation before entering SQLite's short busy timeout.
	if indexDB.WithoutTransaction().DriverName() == "sqlite" {
		select {
		case s.sqliteWriter <- struct{}{}:
			defer func() { <-s.sqliteWriter }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	tx, commit, release, err := indexDB.WithTransaction(ctx)
	if err != nil {
		return err
	}
	defer release()
	// Serialize planning and publication across runtime processes. Readers can
	// keep using the previous committed snapshot if embedding fails.
	if tx.DriverName() == "postgres" {
		_, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", opts.WorkspaceID)
	} else {
		_, err = tx.ExecContext(ctx, "UPDATE workspace_index_configs SET pending=pending WHERE 0")
	}
	if err != nil {
		return err
	}
	index, err := newWorkspaceIndex(runtimetypes.New(tx), setup)
	if err != nil {
		return err
	}
	report, err := index.Build(ctx, root, opts)
	if err != nil {
		return err
	}
	if err := collectWorkspaceGenerations(ctx, tx, opts.WorkspaceID, report.ConfigID); err != nil {
		return err
	}
	return commit(ctx)
}

func (s *workspaceSearch) database(ctx context.Context) (libdbexec.DBManager, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.indexDB != nil {
		return s.indexDB, nil
	}
	var err error
	if dsn := os.Getenv("CONTENOX_INDEX_POSTGRES_DSN"); dsn != "" {
		s.indexDB, err = libdbexec.NewPostgresDBManager(ctx, dsn, runtimetypes.IndexSchema)
	} else {
		s.indexDB, err = libdbexec.NewSQLiteDBManager(ctx, s.profilePath+".index.db", runtimetypes.IndexSchemaSQLite)
	}
	return s.indexDB, err
}

func (s *workspaceSearch) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.indexDB != nil {
		s.indexDB.Close()
		s.indexDB = nil
	}
}

// Bound maintenance per call, even when upgrading an index with many old generations.
func collectWorkspaceGenerations(ctx context.Context, tx libdbexec.Exec, workspaceID, active string) error {
	rows, err := tx.QueryContext(ctx, "SELECT id FROM workspace_index_configs WHERE workspace_id=$1 AND id<>$2 ORDER BY created_at LIMIT 8", workspaceID, active)
	if err != nil {
		return err
	}
	defer rows.Close()
	var obsolete []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		obsolete = append(obsolete, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	store := runtimetypes.New(tx)
	for _, id := range obsolete {
		if err := store.DeleteWorkspaceIndexConfig(ctx, id); err != nil {
			return err
		}
	}
	return nil
}
