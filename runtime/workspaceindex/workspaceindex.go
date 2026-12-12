// Package workspaceindex builds and queries a local hybrid retrieval index.
package workspaceindex

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/contenox/runtime/internal/modeld/admission"
	libdb "github.com/contenox/runtime/libdbexec"
	"github.com/contenox/runtime/runtime/modelrepo/modeldconn"
	"github.com/contenox/runtime/runtime/runtimetypes"
	"github.com/contenox/runtime/runtime/vfs"
	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
)

// ErrNoIndex is the typed refusal every degraded read returns: this workspace
// has no index yet. It is a first-class result, not a failure — a missing
// index remains a first-class absence rather than a hard error.
var ErrNoIndex = errors.New("no index for this workspace")

// ErrEmptyQuestion is returned by Query for a blank question. Embedding
// whitespace produces a vector that ranks arbitrary chunks highly, which reads
// as a confident wrong answer.
var ErrEmptyQuestion = errors.New("search question is empty")

// ErrEmbeddingNotConfigured is returned when the required embedding route is absent.
var ErrEmbeddingNotConfigured = errors.New("workspace index embedding route is not configured")

// ErrEmbeddingDisabled is returned when the operator turned workspace search off.
var ErrEmbeddingDisabled = errors.New("workspace search is turned off")

// ErrEmbeddingRouteChanged requires a new index generation before search can resume.
var ErrEmbeddingRouteChanged = errors.New("workspace index embedding route changed")

// ErrIndexEmpty is the narrower ErrNoIndex: a generation exists but holds no
// chunks, so both retrieval legs have nothing to rank. It wraps ErrNoIndex on
// purpose — every caller that already degrades "no index" stays correct
// without changing — while a caller that wants to say
// which of the two happened can test for this one.
var ErrIndexEmpty = fmt.Errorf("%w: the index exists but holds no chunks", ErrNoIndex)

const (
	// embedConcurrencyDefault bounds in-flight embed calls.
	embedConcurrencyDefault = 4

	// writeBatchDefault is how many embedded chunks accumulate before one
	// AppendWorkspaceChunks call; bounded by SQLite's host-parameter limit.
	writeBatchDefault = 64

	// Maximum candidates per retrieval leg before fusion.
	candidateLimitDefault = 200

	// topKDefault / topKMax bound how many hits a query returns.
	topKDefault = 8
	topKMax     = 50
)

// Embedder generates vectors for workspace content and queries.
type Embedder interface {
	Embed(ctx context.Context, text string) ([]float32, error)
}

// Store is the subset of runtimetypes.Store the index uses;
// runtimetypes.Store satisfies it.
type Store interface {
	CreateWorkspaceIndexConfig(ctx context.Context, cfg *runtimetypes.WorkspaceIndexConfig) error
	StageWorkspaceIndexConfig(ctx context.Context, cfg *runtimetypes.WorkspaceIndexConfig) error
	ActivateWorkspaceIndexConfig(ctx context.Context, id, previousID string) error
	DeleteWorkspaceIndexConfig(ctx context.Context, id string) error
	GetActiveWorkspaceIndexConfig(ctx context.Context, workspaceID string) (*runtimetypes.WorkspaceIndexConfig, error)
	AppendWorkspaceChunks(ctx context.Context, chunks ...*runtimetypes.WorkspaceChunk) error
	ListWorkspaceIndexedFiles(ctx context.Context, configID string) ([]runtimetypes.WorkspaceIndexedFile, error)
	DeleteWorkspaceChunksForPaths(ctx context.Context, configID string, paths ...string) error
	DeleteWorkspaceChunksForConfig(ctx context.Context, configID string) error
	SearchWorkspaceChunks(ctx context.Context, configID string, match string, limit int) ([]*runtimetypes.WorkspaceChunk, error)
	ScanWorkspaceChunks(ctx context.Context, configID string, limit int, afterID ...string) ([]*runtimetypes.WorkspaceChunk, error)
	CountWorkspaceChunks(ctx context.Context, configID string) (int64, error)
}

// Service is the workspace index. Plan reports cost without spending it;
// Build spends it; Query reads; Status reports what exists.
type Service interface {
	// Plan reports what a Build would do — files, chunks, and the number of
	// embed calls — without making any.
	Plan(ctx context.Context, root string, opts BuildOptions) (*BuildPlan, error)

	// Build indexes root into the workspace's index, creating it if needed.
	// Incremental by default; opts.Force rebuilds everything.
	Build(ctx context.Context, root string, opts BuildOptions) (*BuildReport, error)

	// Query returns the topK chunks most similar to question, each a
	// citation (path + line range) with its text, score, and staleness.
	Query(ctx context.Context, workspaceID string, question string, topK int) ([]Hit, error)

	// Status describes the workspace's active index, or ErrNoIndex.
	Status(ctx context.Context, workspaceID string) (*Status, error)
}

// Config is the service's construction-time policy. The zero Config is
// usable except for EmbedModel, which is recorded on every index generation.
type Config struct {
	// EmbeddingFingerprint binds vectors to the artifact, endpoint and execution contract.
	EmbeddingFingerprint string
	// Dimension requires the verified vector width when positive.
	Dimension int
	// EmbedModel / EmbedProvider identify the embedding model behind Embedder.
	EmbedModel    string
	EmbedProvider string
	// ChunkTokens is the per-chunk token budget.
	ChunkTokens int
	// OverlapLines is how many lines each chunk repeats from its
	// predecessor. Zero means the default, not "no overlap".
	OverlapLines int
	// MaxFileBytes is the file-size cap; larger files are counted and skipped.
	MaxFileBytes int64
	// EmbedConcurrency bounds in-flight embed calls.
	EmbedConcurrency int
	// CandidateLimit bounds the lexical leg and, with it, the candidate set
	// the vector leg ranks.
	CandidateLimit int
}

func (c Config) withDefaults() Config {
	if c.ChunkTokens <= 0 {
		c.ChunkTokens = chunkTokensDefault
	}
	if c.OverlapLines < 0 {
		c.OverlapLines = 0
	}
	if c.OverlapLines == 0 {
		c.OverlapLines = overlapLinesDefault
	}
	if c.MaxFileBytes <= 0 {
		c.MaxFileBytes = maxFileBytesDefault
	}
	if c.EmbedConcurrency <= 0 {
		c.EmbedConcurrency = embedConcurrencyDefault
	}
	if c.CandidateLimit <= 0 {
		c.CandidateLimit = candidateLimitDefault
	}
	return c
}

// BuildOptions scopes one build.
type BuildOptions struct {
	Cache *FileCache
	// AllowFile applies the caller's read policy before file contents are opened.
	AllowFile func(context.Context, string) (bool, error)
	// WorkspaceID scopes the index. Required.
	WorkspaceID string
	// Force rebuilds every file instead of only the changed ones.
	Force bool
	// Progress, when set, is called as the build advances, from the build's
	// own goroutine only.
	Progress func(Progress)
}

// Phase names where a build is.
type Phase string

const (
	PhasePlanning  Phase = "planning"
	PhaseEmbedding Phase = "embedding"
	PhaseDone      Phase = "done"
)

// Progress is one step report. Totals come from the plan, so a caller can
// render a proportion from the first event onward.
type Progress struct {
	Phase       Phase
	Path        string
	Files       int
	FilesTotal  int
	Chunks      int
	ChunksTotal int
	Plan        *BuildPlan
}

// BuildPlan is the honest cost estimate produced before anything is embedded.
type BuildPlan struct {
	EmbeddingFingerprint string `json:"embeddingFingerprint"`
	WorkspaceID          string `json:"workspaceId"`
	Root                 string `json:"root"`
	// ConfigID is the existing index generation this build would extend, or
	// "" when it would create one.
	ConfigID      string `json:"configId,omitempty"`
	EmbedModel    string `json:"embedModel,omitempty"`
	EmbedProvider string `json:"embedProvider,omitempty"`
	// CutOver reports that this build would create a new index generation
	// rather than extend the existing one.
	CutOver bool `json:"cutOver,omitempty"`
	// Files / Chunks describe the whole selected tree.
	Files  int   `json:"files"`
	Chunks int   `json:"chunks"`
	Bytes  int64 `json:"bytes"`
	// FilesChanged / ChunksToWrite describe the work: every chunk of every
	// changed file gets written.
	FilesChanged  int `json:"filesChanged"`
	ChunksToWrite int `json:"chunksToWrite"`
	// EmbedCalls is what that work costs at the model: one call per chunk written.
	EmbedCalls int `json:"embedCalls"`
	// ChunksReused / FilesDeleted describe what incremental avoids and cleans.
	ChunksReused int `json:"chunksReused"`
	FilesDeleted int `json:"filesDeleted"`
	// SkippedBinary / SkippedOversize / SkippedGenerated are files selection refused.
	SkippedBinary    int `json:"skippedBinary"`
	SkippedOversize  int `json:"skippedOversize"`
	SkippedGenerated int `json:"skippedGenerated"`
}

// BuildReport is what a build actually did.
type BuildReport struct {
	Plan          BuildPlan `json:"plan"`
	ConfigID      string    `json:"configId"`
	ChunksWritten int       `json:"chunksWritten"`
	ChunksDeleted int       `json:"chunksDeleted"`
	// EmbedCalls counts calls actually made, including the dimension probe
	// a new index generation costs.
	EmbedCalls int           `json:"embedCalls"`
	Duration   time.Duration `json:"durationNanoseconds"`
}

// Status describes a workspace's active index and its embedding identity.
type Status struct {
	EmbeddingFingerprint string    `json:"embeddingFingerprint"`
	ConfigID             string    `json:"configId"`
	WorkspaceID          string    `json:"workspaceId"`
	Root                 string    `json:"root"`
	EmbedModel           string    `json:"embedModel,omitempty"`
	EmbedProvider        string    `json:"embedProvider,omitempty"`
	Dimension            int       `json:"dimension"`
	ChunkTokens          int       `json:"chunkTokens"`
	ChunkOverlap         int       `json:"chunkOverlap"`
	Chunks               int64     `json:"chunks"`
	CreatedAt            time.Time `json:"createdAt"`
}

// Hit is one ranked search result: a citation, its text, its score, and
// whether the file moved underneath it.
type Hit struct {
	Path      string
	StartLine int
	EndLine   int
	Text      string
	// Score is the Reciprocal Rank Fusion score, not a similarity: it is a
	// sum of 1/(rrfK + rank) over the legs that returned this chunk, so its
	// magnitude is meaningful only against the other hits of the same query.
	Score float64
	// Stale means the file's content sha no longer matches what was
	// indexed (or the file is gone). A stale hit is still returned, never
	// silently presented as current.
	Stale bool
}

type service struct {
	store    Store
	embedder Embedder
	tokens   TokenCounter
	cfg      Config
}

// New builds the index service over a complete embedding route.
func New(store Store, embedder Embedder, tokens TokenCounter, cfg Config) (Service, error) {
	if store == nil {
		return nil, errors.New("workspace index store is required")
	}
	if embedder == nil || strings.TrimSpace(cfg.EmbedModel) == "" || strings.TrimSpace(cfg.EmbedProvider) == "" {
		return nil, ErrEmbeddingNotConfigured
	}
	if tokens == nil {
		return nil, errors.New("workspace index token counter is required")
	}
	return &service{
		store:    store,
		embedder: embedder,
		tokens:   tokens,
		cfg:      cfg.withDefaults(),
	}, nil
}

func (s *service) Status(ctx context.Context, workspaceID string) (*Status, error) {
	cfg, err := s.activeConfig(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	if !s.sameEmbedding(cfg) {
		return nil, ErrEmbeddingRouteChanged
	}
	n, err := s.store.CountWorkspaceChunks(ctx, cfg.ID)
	if err != nil {
		return nil, err
	}
	return &Status{
		EmbeddingFingerprint: cfg.EmbeddingFingerprint,
		ConfigID:             cfg.ID,
		WorkspaceID:          cfg.WorkspaceID,
		Root:                 cfg.Root,
		EmbedModel:           cfg.EmbedModel,
		EmbedProvider:        cfg.EmbedProvider,
		Dimension:            cfg.Dimension,
		ChunkTokens:          cfg.ChunkTokens,
		ChunkOverlap:         cfg.ChunkOverlap,
		Chunks:               n,
		CreatedAt:            cfg.CreatedAt,
	}, nil
}

// activeConfig loads the workspace's live index generation, translating "no
// rows" into ErrNoIndex.
func (s *service) activeConfig(ctx context.Context, workspaceID string) (*runtimetypes.WorkspaceIndexConfig, error) {
	cfg, err := s.store.GetActiveWorkspaceIndexConfig(ctx, workspaceID)
	if err != nil {
		if errors.Is(err, libdb.ErrNotFound) {
			return nil, fmt.Errorf("%w (workspace %s)", ErrNoIndex, workspaceID)
		}
		return nil, err
	}
	return cfg, nil
}

func (s *service) Plan(ctx context.Context, root string, opts BuildOptions) (*BuildPlan, error) {
	plan, _, err := s.plan(ctx, root, opts)
	return plan, err
}

// plan walks the tree, chunks it, and diffs it against what is already
// indexed, without embedding anything. It returns the plan plus the
// per-file content shas keyed by path, which Build reuses.
func (s *service) plan(ctx context.Context, root string, opts BuildOptions) (*BuildPlan, map[string]string, error) {
	if strings.TrimSpace(opts.WorkspaceID) == "" {
		return nil, nil, errors.New("workspaceindex: WorkspaceID is required")
	}
	resolvedRoot, err := vfs.ResolveRoot(root)
	if err != nil {
		return nil, nil, fmt.Errorf("workspaceindex: resolve root: %w", err)
	}

	plan := &BuildPlan{
		EmbeddingFingerprint: s.cfg.EmbeddingFingerprint,
		WorkspaceID:          opts.WorkspaceID,
		Root:                 resolvedRoot,
		EmbedModel:           s.cfg.EmbedModel,
		EmbedProvider:        s.cfg.EmbedProvider,
	}

	// Which generation would this build write into?
	active, err := s.store.GetActiveWorkspaceIndexConfig(ctx, opts.WorkspaceID)
	switch {
	case err != nil && !errors.Is(err, libdb.ErrNotFound):
		return nil, nil, err
	case err != nil: // no index yet
		plan.CutOver = true
	case s.compatible(active, resolvedRoot):
		plan.ConfigID = active.ID
	default:
		// Incompatible config: cut over to a new generation rather than mix
		// vectors from two models in one table.
		plan.CutOver = true
	}

	// What is already indexed, for the incremental diff.
	indexed := map[string]runtimetypes.WorkspaceIndexedFile{}
	if plan.ConfigID != "" && !opts.Force {
		files, err := s.store.ListWorkspaceIndexedFiles(ctx, plan.ConfigID)
		if err != nil {
			return nil, nil, err
		}
		for _, f := range files {
			indexed[f.Path] = f
		}
	}

	onDisk := make(map[string]string, len(indexed))
	stats, err := walkWorkspaceFiles(ctx, resolvedRoot, s.cfg.MaxFileBytes, opts.AllowFile, opts.Cache, func(rel string) string { return indexed[rel].ContentSHA }, func(f sourceFile) error {
		onDisk[f.RelPath] = f.SHA
		if prev, ok := indexed[f.RelPath]; ok && prev.ContentSHA == f.SHA {
			plan.Chunks += prev.Chunks
			plan.ChunksReused += prev.Chunks
			return nil
		}
		chunks, err := chunkFile(ctx, s.tokens, s.cfg.EmbedModel, f, s.cfg.ChunkTokens, s.cfg.OverlapLines)
		if err != nil {
			return err
		}
		plan.Chunks += len(chunks)
		plan.FilesChanged++
		plan.ChunksToWrite += len(chunks)
		if s.embedder != nil {
			plan.EmbedCalls += len(chunks)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	plan.Files = stats.Selected
	plan.Bytes = stats.Bytes
	plan.SkippedBinary = stats.SkippedBinary
	plan.SkippedOversize = stats.SkippedOversize
	plan.SkippedGenerated = stats.SkippedGenerated

	for path := range indexed {
		if _, ok := onDisk[path]; !ok {
			plan.FilesDeleted++
		}
	}
	return plan, onDisk, nil
}

// compatible reports whether an existing index generation may be extended
// by a build under the current config.
func (s *service) compatible(active *runtimetypes.WorkspaceIndexConfig, root string) bool {
	return s.sameEmbedding(active) &&
		active.Root == root &&
		active.ChunkTokens == s.cfg.ChunkTokens &&
		active.ChunkOverlap == s.cfg.OverlapLines
}

func (s *service) sameEmbedding(active *runtimetypes.WorkspaceIndexConfig) bool {
	return active.EmbedModel == s.cfg.EmbedModel &&
		active.EmbedProvider == s.cfg.EmbedProvider &&
		active.EmbeddingFingerprint == s.cfg.EmbeddingFingerprint &&
		(s.cfg.Dimension <= 0 || active.Dimension == s.cfg.Dimension)
}

func (s *service) Build(ctx context.Context, root string, opts BuildOptions) (*BuildReport, error) {
	started := time.Now()
	plan, onDisk, err := s.plan(ctx, root, opts)
	if err != nil {
		return nil, err
	}
	report := &BuildReport{Plan: *plan, ConfigID: plan.ConfigID}

	// The caller learns the embed-call count before the first call.
	emit(opts.Progress, Progress{
		Phase:       PhasePlanning,
		FilesTotal:  plan.FilesChanged,
		ChunksTotal: plan.ChunksToWrite,
		Plan:        plan,
	})

	indexConfig, err := s.ensureConfig(ctx, plan, opts, report)
	if err != nil {
		return nil, err
	}
	report.ConfigID = indexConfig.ID

	// Forced/new generation clears everything; otherwise only changed/vanished files.
	if opts.Force && !plan.CutOver {
		before, err := s.store.CountWorkspaceChunks(ctx, indexConfig.ID)
		if err != nil {
			return nil, err
		}
		if err := s.store.DeleteWorkspaceChunksForConfig(ctx, indexConfig.ID); err != nil {
			return nil, err
		}
		report.ChunksDeleted = int(before)
	} else if !plan.CutOver && (plan.FilesDeleted > 0 || plan.FilesChanged > 0) {
		stale, staleChunks, err := s.stalePaths(ctx, indexConfig.ID, onDisk)
		if err != nil {
			return nil, err
		}
		if len(stale) > 0 {
			if err := s.store.DeleteWorkspaceChunksForPaths(ctx, indexConfig.ID, stale...); err != nil {
				return nil, err
			}
			report.ChunksDeleted = staleChunks
		}
	}

	// Nothing to write, but the walk above still ran and any deletions already happened.
	if plan.ChunksToWrite == 0 {
		emit(opts.Progress, Progress{Phase: PhaseDone, ChunksTotal: 0, FilesTotal: 0, Plan: plan})
		report.Plan = *plan
		report.Duration = time.Since(started)
		return report, nil
	}

	written, calls, err := s.embedAndWrite(ctx, indexConfig, plan, opts, onDisk)
	report.ChunksWritten = written
	report.EmbedCalls += calls
	report.Plan = *plan
	report.Duration = time.Since(started)
	if err != nil {
		return nil, err
	}
	emit(opts.Progress, Progress{
		Phase:       PhaseDone,
		Files:       plan.FilesChanged,
		FilesTotal:  plan.FilesChanged,
		Chunks:      written,
		ChunksTotal: plan.ChunksToWrite,
		Plan:        plan,
	})
	return report, nil
}

func (s *service) ensureConfig(ctx context.Context, plan *BuildPlan, opts BuildOptions, report *BuildReport) (*runtimetypes.WorkspaceIndexConfig, error) {
	if !plan.CutOver && plan.ConfigID != "" {
		return s.store.GetActiveWorkspaceIndexConfig(ctx, opts.WorkspaceID)
	}
	probe, err := s.embedder.Embed(modeldconn.WithAdmissionOptions(ctx, modeldconn.AdmissionOptions{Priority: admission.Background}), "dimension probe")
	if err != nil {
		return nil, fmt.Errorf("workspaceindex: embedding model %q (provider %q) is unusable: %w", s.cfg.EmbedModel, s.cfg.EmbedProvider, err)
	}
	report.EmbedCalls++
	if len(probe) == 0 {
		return nil, fmt.Errorf("workspaceindex: embedding model %q returned a zero-length vector", s.cfg.EmbedModel)
	}
	dimension := len(probe)
	if s.cfg.Dimension > 0 && dimension != s.cfg.Dimension {
		return nil, fmt.Errorf("%w: verified route declares %d dimensions but returned %d", runtimetypes.ErrVectorDimensionMismatch, s.cfg.Dimension, dimension)
	}
	cfg := &runtimetypes.WorkspaceIndexConfig{
		EmbeddingFingerprint: s.cfg.EmbeddingFingerprint,
		ID:                   uuid.NewString(),
		WorkspaceID:          opts.WorkspaceID,
		Root:                 plan.Root,
		EmbedModel:           s.cfg.EmbedModel,
		EmbedProvider:        s.cfg.EmbedProvider,
		Dimension:            dimension,
		ChunkTokens:          s.cfg.ChunkTokens,
		ChunkOverlap:         s.cfg.OverlapLines,
		CreatedAt:            time.Now().UTC(),
	}
	if err := s.store.CreateWorkspaceIndexConfig(ctx, cfg); err != nil {
		return nil, err
	}
	plan.ConfigID = cfg.ID
	return cfg, nil
}

// stalePaths lists the indexed paths whose chunks this build must drop —
// changed or deleted files — and how many chunks they hold.
func (s *service) stalePaths(ctx context.Context, configID string, onDisk map[string]string) ([]string, int, error) {
	indexed, err := s.store.ListWorkspaceIndexedFiles(ctx, configID)
	if err != nil {
		return nil, 0, err
	}
	var out []string
	var chunks int
	for _, f := range indexed {
		sha, present := onDisk[f.Path]
		if !present || sha != f.ContentSHA {
			out = append(out, f.Path)
			chunks += f.Chunks
		}
	}
	sort.Strings(out)
	return out, chunks, nil
}

// embedAndWrite walks the tree a second time, embedding the chunks of
// changed files through a bounded worker pool and writing them in batches.
// The second walk keeps peak memory at one file plus one batch regardless
// of repository size.
func (s *service) embedAndWrite(ctx context.Context, cfg *runtimetypes.WorkspaceIndexConfig, plan *BuildPlan, opts BuildOptions, onDisk map[string]string) (int, int, error) {
	indexed := map[string]string{}
	if !plan.CutOver && !opts.Force {
		files, err := s.store.ListWorkspaceIndexedFiles(ctx, cfg.ID)
		if err != nil {
			return 0, 0, err
		}
		for _, f := range files {
			indexed[f.Path] = f.ContentSHA
		}
	}

	var (
		pending      []Chunk
		written      int
		calls        int
		filesDone    int
		chunksTotal  = plan.ChunksToWrite
		filesChanged = plan.FilesChanged
	)

	// flush embeds and writes everything accumulated, only ever at a file
	// boundary: a file's chunks are written together or not at all, so a
	// cancelled build never leaves a file half-indexed under a sha that
	// reads as done. A failing write deletes every path in the flush before
	// returning.
	flush := func() error {
		if len(pending) == 0 {
			return nil
		}
		rows, attempted, err := s.embedBatch(ctx, cfg, pending)
		calls += attempted
		if err != nil {
			return err
		}
		for start := 0; start < len(rows); start += writeBatchDefault {
			end := min(start+writeBatchDefault, len(rows))
			if err := s.store.AppendWorkspaceChunks(ctx, rows[start:end]...); err != nil {
				s.discardPartialFlush(ctx, cfg.ID, pending)
				return err
			}
			written += end - start
		}
		pending = pending[:0]
		return nil
	}

	_, err := walkWorkspaceFiles(ctx, cfg.Root, s.cfg.MaxFileBytes, opts.AllowFile, opts.Cache, func(rel string) string { return indexed[rel] }, func(f sourceFile) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if expected, ok := onDisk[f.RelPath]; !ok || expected != f.SHA {
			return fmt.Errorf("workspace selection or file changed during indexing: %s; retry the search", f.RelPath)
		}
		if sha, ok := indexed[f.RelPath]; ok && sha == f.SHA {
			return nil // unchanged: its chunks were never deleted
		}
		chunks, err := chunkFile(ctx, s.tokens, s.cfg.EmbedModel, f, s.cfg.ChunkTokens, s.cfg.OverlapLines)
		if err != nil {
			return err
		}
		filesDone++
		emit(opts.Progress, Progress{
			Phase:       PhaseEmbedding,
			Path:        f.RelPath,
			Files:       filesDone,
			FilesTotal:  filesChanged,
			Chunks:      written,
			ChunksTotal: chunksTotal,
		})
		pending = append(pending, chunks...)
		// Flush on the file boundary only — see flush's comment.
		if len(pending) >= writeBatchDefault {
			return flush()
		}
		return nil
	})
	if err != nil {
		return written, calls, err
	}
	if err := flush(); err != nil {
		return written, calls, err
	}
	return written, calls, nil
}

// discardPartialFlush drops the chunks of every path in a failed flush, on
// a context detached from cancellation so cleanup still runs.
func (s *service) discardPartialFlush(ctx context.Context, configID string, pending []Chunk) {
	seen := map[string]struct{}{}
	paths := make([]string, 0, len(pending))
	for _, c := range pending {
		if _, ok := seen[c.Path]; ok {
			continue
		}
		seen[c.Path] = struct{}{}
		paths = append(paths, c.Path)
	}
	if len(paths) == 0 {
		return
	}
	_ = s.store.DeleteWorkspaceChunksForPaths(context.WithoutCancel(ctx), configID, paths...)
}

func (s *service) embedBatch(ctx context.Context, cfg *runtimetypes.WorkspaceIndexConfig, chunks []Chunk) ([]*runtimetypes.WorkspaceChunk, int, error) {
	ctx = modeldconn.WithAdmissionOptions(ctx, modeldconn.AdmissionOptions{Priority: admission.Background})
	rows := make([]*runtimetypes.WorkspaceChunk, len(chunks))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(s.cfg.EmbedConcurrency)

	var attempted atomic.Int64
	var mu sync.Mutex
	for i, c := range chunks {
		g.Go(func() error {
			attempted.Add(1)
			vec, err := s.embedder.Embed(gctx, c.Text)
			if err != nil {
				return fmt.Errorf("embed %s:%d-%d: %w", c.Path, c.StartLine, c.EndLine, err)
			}
			if len(vec) != cfg.Dimension {
				return fmt.Errorf("%w: %s:%d-%d embedded to %d dimensions, index %s declares %d — the embedding model changed under this index; rebuild with --force",
					runtimetypes.ErrVectorDimensionMismatch, c.Path, c.StartLine, c.EndLine, len(vec), cfg.ID, cfg.Dimension)
			}
			row := newChunkRow(cfg, c, vec)
			mu.Lock()
			rows[i] = row
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, int(attempted.Load()), err
	}
	return rows, int(attempted.Load()), nil
}

func newChunkRow(cfg *runtimetypes.WorkspaceIndexConfig, c Chunk, vec []float32) *runtimetypes.WorkspaceChunk {
	return &runtimetypes.WorkspaceChunk{
		ID:          uuid.NewString(),
		ConfigID:    cfg.ID,
		WorkspaceID: cfg.WorkspaceID,
		Path:        c.Path,
		StartLine:   c.StartLine,
		EndLine:     c.EndLine,
		ContentSHA:  c.SHA,
		Text:        c.Text,
		Vector:      vec,
	}
}

func emit(fn func(Progress), p Progress) {
	if fn != nil {
		fn(p)
	}
}
