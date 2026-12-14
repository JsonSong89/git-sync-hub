package agent

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"git-sync-hub/pkg/protocol"
)

// RepoStatus is an immutable snapshot of one managed repository's runtime state.
type RepoStatus struct {
	Index         int
	Config        RepoConfig
	RepoKey       string
	RemoteURL     string
	NormalizedURL string
	CurrentBranch string
	Hash          string
	CommitTime    int64
	Status        string
	Message       string
	Syncing       bool
	LastSyncAt    time.Time
	LastPushAt    time.Time
	NextPushAt    time.Time
	InitError     string
}

type repoOp int

const (
	opSync repoOp = iota
	opPush
)

type managedRepo struct {
	index int
	cfg   RepoConfig

	mu            sync.Mutex
	running       bool
	pendingSync   bool
	pendingPush   bool
	repoKey       string
	remoteURL     string
	normalizedURL string
	currentBranch string
	hash          string
	commitTime    int64
	status        string
	message       string
	lastSyncAt    time.Time
	lastPushAt    time.Time
	nextPushAt    time.Time
	suppressUntil time.Time
	initError     string
}

// Manager coordinates multiple local repositories with per-repo mutual
// exclusion and notification coalescing per SPEC v1.0 §4.2 & §5.3.
type Manager struct {
	runner *GitRunner
	logger *slog.Logger

	mu       sync.RWMutex
	repos    []*managedRepo
	byKey    map[string][]*managedRepo
	onReport func(protocol.StatusReportPayload)
	onChange func()

	wg sync.WaitGroup
}

// NewManager creates a Manager for the given repo configurations and inspects
// each repository to compute its RepoKey and initial HEAD state.
func NewManager(ctx context.Context, configs []RepoConfig, runner *GitRunner, logger *slog.Logger) *Manager {
	if runner == nil {
		runner = NewGitRunner(logger)
	}
	if logger == nil {
		logger = slog.Default()
	}
	m := &Manager{
		runner: runner,
		logger: logger,
		byKey:  make(map[string][]*managedRepo),
	}
	m.LoadRepos(ctx, configs)
	return m
}

// SetCallbacks wires status report delivery and UI/observer change notifications.
func (m *Manager) SetCallbacks(onReport func(protocol.StatusReportPayload), onChange func()) {
	m.mu.Lock()
	m.onReport = onReport
	m.onChange = onChange
	m.mu.Unlock()
}

// LoadRepos initializes or replaces the managed repositories and inspects them.
func (m *Manager) LoadRepos(ctx context.Context, configs []RepoConfig) {
	list := make([]*managedRepo, 0, len(configs))
	byKey := make(map[string][]*managedRepo)

	for i, cfg := range configs {
		cfg.ApplyDefaults()
		mr := &managedRepo{
			index:   i,
			cfg:     cfg,
			status:  "idle",
			message: "等待同步",
		}
		if info, err := m.runner.Inspect(ctx, cfg); err != nil {
			mr.initError = err.Error()
			mr.status = protocol.StatusError
			mr.message = "初始化失败: " + err.Error()
			m.logger.Warn("inspect repo failed", "path", cfg.Path, "branch", cfg.Branch, "err", err)
		} else {
			mr.repoKey = info.RepoKey
			mr.remoteURL = info.RemoteURL
			mr.normalizedURL = info.NormalizedURL
			mr.currentBranch = info.CurrentBranch
			mr.hash = info.Hash
			mr.commitTime = info.CommitTime
			mr.status = protocol.StatusUpToDate
			mr.message = "已就绪"
			byKey[info.RepoKey] = append(byKey[info.RepoKey], mr)
			m.logger.Info("repo initialized",
				"path", cfg.Path,
				"branch", cfg.Branch,
				"repo_key", info.RepoKey,
				"hash", shortHash(info.Hash),
			)
		}
		list = append(list, mr)
	}

	m.mu.Lock()
	m.repos = list
	m.byKey = byKey
	cb := m.onChange
	m.mu.Unlock()

	if cb != nil {
		cb()
	}
}

// RegisterRepos refreshes HEAD state for all initialized repositories and
// returns the deduplicated list for a protocol.RegisterPayload.
func (m *Manager) RegisterRepos(ctx context.Context) []protocol.RegisterRepo {
	m.mu.RLock()
	list := append([]*managedRepo(nil), m.repos...)
	m.mu.RUnlock()

	bestByKey := make(map[string]protocol.RegisterRepo)
	order := make([]string, 0, len(list))

	for _, mr := range list {
		// Best-effort refresh so register carries the latest HEAD & %ct.
		info, err := m.runner.Inspect(ctx, mr.cfg)
		mr.mu.Lock()
		if err == nil {
			mr.repoKey = info.RepoKey
			mr.remoteURL = info.RemoteURL
			mr.normalizedURL = info.NormalizedURL
			mr.currentBranch = info.CurrentBranch
			mr.hash = info.Hash
			mr.commitTime = info.CommitTime
			mr.initError = ""
		}
		key := mr.repoKey
		hash := mr.hash
		ct := mr.commitTime
		mr.mu.Unlock()

		if key == "" {
			continue
		}
		existing, exists := bestByKey[key]
		if !exists {
			order = append(order, key)
			bestByKey[key] = protocol.RegisterRepo{
				RepoKey:    key,
				Hash:       hash,
				CommitTime: ct,
			}
		} else if ct > existing.CommitTime {
			bestByKey[key] = protocol.RegisterRepo{
				RepoKey:    key,
				Hash:       hash,
				CommitTime: ct,
			}
		}
	}

	// Re-index byKey in case a previously broken repo became valid on reconnect.
	m.mu.Lock()
	byKey := make(map[string][]*managedRepo)
	for _, mr := range m.repos {
		mr.mu.Lock()
		k := mr.repoKey
		mr.mu.Unlock()
		if k != "" {
			byKey[k] = append(byKey[k], mr)
		}
	}
	m.byKey = byKey
	cb := m.onChange
	m.mu.Unlock()
	if cb != nil {
		cb()
	}

	out := make([]protocol.RegisterRepo, 0, len(order))
	for _, k := range order {
		out = append(out, bestByKey[k])
	}
	return out
}

// TriggerByKey schedules a coalesced sync for every non-paused managed repo matching repoKey.
func (m *Manager) TriggerByKey(ctx context.Context, repoKey, reason string) int {
	m.mu.RLock()
	targets := append([]*managedRepo(nil), m.byKey[repoKey]...)
	m.mu.RUnlock()

	triggered := 0
	for _, mr := range targets {
		if mr.isPaused() {
			m.logger.Debug("sync skipped (repo paused)", "path", mr.cfg.Path, "reason", reason)
			continue
		}
		m.scheduleRepo(ctx, mr, opSync, reason)
		triggered++
	}
	return triggered
}

// TriggerByIndex schedules a coalesced sync for the repository at index idx.
func (m *Manager) TriggerByIndex(ctx context.Context, idx int, reason string) bool {
	target := m.repoAt(idx)
	if target == nil {
		return false
	}
	if reason != "manual" && target.isPaused() {
		return false
	}
	m.scheduleRepo(ctx, target, opSync, reason)
	return true
}

// TriggerPushByIndex schedules a coalesced auto-commit & push for the repository at index idx.
func (m *Manager) TriggerPushByIndex(ctx context.Context, idx int, reason string) bool {
	target := m.repoAt(idx)
	if target == nil {
		return false
	}
	if reason != "manual_push" && target.isPaused() {
		return false
	}
	m.scheduleRepo(ctx, target, opPush, reason)
	return true
}

// TriggerAll schedules a coalesced sync for every non-paused configured repository.
func (m *Manager) TriggerAll(ctx context.Context, reason string) {
	m.mu.RLock()
	list := append([]*managedRepo(nil), m.repos...)
	m.mu.RUnlock()

	for _, mr := range list {
		if mr.isPaused() {
			continue
		}
		m.scheduleRepo(ctx, mr, opSync, reason)
	}
}

// SetRepoPaused updates the paused flag of repository idx in place.
func (m *Manager) SetRepoPaused(idx int, paused bool) bool {
	mr := m.repoAt(idx)
	if mr == nil {
		return false
	}
	mr.mu.Lock()
	mr.cfg.Paused = paused
	if paused {
		mr.nextPushAt = time.Time{}
	}
	mr.mu.Unlock()
	m.notifyChange()
	return true
}

// IsRepoSuppressed reports whether filesystem events for repo idx should be
// ignored because the repo is paused, currently running a Git operation, or
// within the brief post-sync cooldown window.
func (m *Manager) IsRepoSuppressed(idx int) bool {
	mr := m.repoAt(idx)
	if mr == nil {
		return true
	}
	mr.mu.Lock()
	suppressed := mr.cfg.Paused || mr.running || time.Now().Before(mr.suppressUntil)
	mr.mu.Unlock()
	return suppressed
}

// SetNextPushAt records the scheduled auto-push timestamp (or zero to clear).
func (m *Manager) SetNextPushAt(idx int, next time.Time) {
	mr := m.repoAt(idx)
	if mr == nil {
		return
	}
	mr.mu.Lock()
	changed := !mr.nextPushAt.Equal(next)
	mr.nextPushAt = next
	mr.mu.Unlock()
	if changed {
		m.notifyChange()
	}
}

func (m *Manager) repoAt(idx int) *managedRepo {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if idx < 0 || idx >= len(m.repos) {
		return nil
	}
	return m.repos[idx]
}

func (mr *managedRepo) isPaused() bool {
	mr.mu.Lock()
	p := mr.cfg.Paused
	mr.mu.Unlock()
	return p
}

// Wait blocks until all in-flight repository sync goroutines complete.
func (m *Manager) Wait() {
	m.wg.Wait()
}

// Snapshots returns a read-only copy of every managed repository's current state.
func (m *Manager) Snapshots() []RepoStatus {
	m.mu.RLock()
	list := append([]*managedRepo(nil), m.repos...)
	m.mu.RUnlock()

	out := make([]RepoStatus, 0, len(list))
	for _, mr := range list {
		mr.mu.Lock()
		out = append(out, RepoStatus{
			Index:         mr.index,
			Config:        mr.cfg,
			RepoKey:       mr.repoKey,
			RemoteURL:     mr.remoteURL,
			NormalizedURL: mr.normalizedURL,
			CurrentBranch: mr.currentBranch,
			Hash:          mr.hash,
			CommitTime:    mr.commitTime,
			Status:        mr.status,
			Message:       mr.message,
			Syncing:       mr.running,
			LastSyncAt:    mr.lastSyncAt,
			LastPushAt:    mr.lastPushAt,
			NextPushAt:    mr.nextPushAt,
			InitError:     mr.initError,
		})
		mr.mu.Unlock()
	}
	return out
}

func (m *Manager) scheduleRepo(ctx context.Context, mr *managedRepo, op repoOp, reason string) {
	mr.mu.Lock()
	if mr.running {
		// Coalesce concurrent notifications into at most 1 follow-up sync/push.
		if op == opPush {
			mr.pendingPush = true
		} else {
			mr.pendingSync = true
		}
		mr.mu.Unlock()
		m.logger.Debug("repo task coalesced (already running)", "path", mr.cfg.Path, "reason", reason)
		return
	}
	mr.running = true
	mr.pendingSync = false
	mr.pendingPush = false
	mr.mu.Unlock()

	m.notifyChange()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		curOp := op
		curReason := reason
		for {
			if curOp == opPush {
				m.runPushOnce(ctx, mr, curReason)
			} else {
				m.runOnce(ctx, mr, curReason)
			}

			mr.mu.Lock()
			if ctx.Err() != nil {
				mr.running = false
				mr.pendingSync = false
				mr.pendingPush = false
				mr.mu.Unlock()
				m.notifyChange()
				return
			}
			if mr.pendingSync {
				mr.pendingSync = false
				curOp = opSync
				curReason = "coalesced"
				mr.mu.Unlock()
				continue
			}
			if mr.pendingPush {
				mr.pendingPush = false
				curOp = opPush
				curReason = "coalesced_push"
				mr.mu.Unlock()
				continue
			}
			mr.running = false
			mr.mu.Unlock()
			m.notifyChange()
			return
		}
	}()
}

func (m *Manager) runOnce(ctx context.Context, mr *managedRepo, reason string) {
	mr.mu.Lock()
	cfg := mr.cfg
	repoKey := mr.repoKey
	mr.mu.Unlock()

	// If initial inspection failed earlier (e.g. repo wasn't ready yet), try inspecting again.
	if repoKey == "" {
		if info, err := m.runner.Inspect(ctx, cfg); err == nil {
			repoKey = info.RepoKey
			mr.mu.Lock()
			mr.repoKey = info.RepoKey
			mr.remoteURL = info.RemoteURL
			mr.normalizedURL = info.NormalizedURL
			mr.currentBranch = info.CurrentBranch
			mr.hash = info.Hash
			mr.commitTime = info.CommitTime
			mr.initError = ""
			mr.mu.Unlock()
		}
	}

	m.logger.Info("syncing repo", "path", cfg.Path, "branch", cfg.Branch, "reason", reason)
	res := m.runner.Sync(ctx, cfg, repoKey)

	mr.mu.Lock()
	if res.CurrentBranch != "" {
		mr.currentBranch = res.CurrentBranch
	}
	if res.Hash != "" {
		mr.hash = res.Hash
	}
	if res.CommitTime > 0 {
		mr.commitTime = res.CommitTime
	}
	mr.status = res.Status
	mr.message = res.Message
	mr.lastSyncAt = time.Now()
	if res.Status == protocol.StatusSynced {
		mr.suppressUntil = time.Now().Add(1500 * time.Millisecond)
	}
	if res.Status != protocol.StatusError {
		mr.initError = ""
	}
	mr.mu.Unlock()

	logFn := m.logger.Info
	if res.Status == protocol.StatusError || res.Status == protocol.StatusConflictAborted {
		logFn = m.logger.Warn
	}
	logFn("repo sync finished",
		"path", cfg.Path,
		"branch", cfg.Branch,
		"status", res.Status,
		"hash", shortHash(res.Hash),
		"message", res.Message,
	)

	m.mu.RLock()
	reportCb := m.onReport
	m.mu.RUnlock()

	if reportCb != nil && repoKey != "" {
		reportCb(protocol.StatusReportPayload{
			RepoKey:    repoKey,
			Hash:       res.Hash,
			CommitTime: res.CommitTime,
			Status:     res.Status,
			Message:    res.Message,
		})
	}
	m.notifyChange()
}

func (m *Manager) runPushOnce(ctx context.Context, mr *managedRepo, reason string) {
	mr.mu.Lock()
	cfg := mr.cfg
	repoKey := mr.repoKey
	mr.nextPushAt = time.Time{}
	mr.mu.Unlock()

	if repoKey == "" {
		if info, err := m.runner.Inspect(ctx, cfg); err == nil {
			repoKey = info.RepoKey
			mr.mu.Lock()
			mr.repoKey = info.RepoKey
			mr.remoteURL = info.RemoteURL
			mr.normalizedURL = info.NormalizedURL
			mr.currentBranch = info.CurrentBranch
			mr.hash = info.Hash
			mr.commitTime = info.CommitTime
			mr.initError = ""
			mr.mu.Unlock()
		}
	}

	m.logger.Info("auto-push checking repo", "path", cfg.Path, "branch", cfg.Branch, "reason", reason)
	res := m.runner.AutoCommitAndPush(ctx, cfg, repoKey)

	now := time.Now()
	mr.mu.Lock()
	if res.CurrentBranch != "" {
		mr.currentBranch = res.CurrentBranch
	}
	if res.Hash != "" {
		mr.hash = res.Hash
	}
	if res.CommitTime > 0 {
		mr.commitTime = res.CommitTime
	}
	mr.status = res.Status
	mr.message = res.Message
	mr.lastSyncAt = now
	if res.Pushed {
		mr.lastPushAt = now
	}
	if res.Pushed || res.Status == protocol.StatusSynced {
		mr.suppressUntil = now.Add(1500 * time.Millisecond)
	}
	if res.Status != protocol.StatusError {
		mr.initError = ""
	}
	mr.mu.Unlock()

	logFn := m.logger.Info
	if res.Status == protocol.StatusError || res.Status == protocol.StatusConflictAborted {
		logFn = m.logger.Warn
	}
	logFn("repo auto-push finished",
		"path", cfg.Path,
		"branch", cfg.Branch,
		"status", res.Status,
		"pushed", res.Pushed,
		"hash", shortHash(res.Hash),
		"message", res.Message,
	)

	m.mu.RLock()
	reportCb := m.onReport
	m.mu.RUnlock()

	// Report new HEAD to relay server when pushed or synced (or on error/conflict),
	// so the server tracks our updated hash and suppresses redundant webhook echoes.
	if reportCb != nil && repoKey != "" && (res.Pushed || res.Status != protocol.StatusUpToDate) {
		reportCb(protocol.StatusReportPayload{
			RepoKey:    repoKey,
			Hash:       res.Hash,
			CommitTime: res.CommitTime,
			Status:     res.Status,
			Message:    res.Message,
		})
	}
	m.notifyChange()
}

func (m *Manager) notifyChange() {
	m.mu.RLock()
	cb := m.onChange
	m.mu.RUnlock()
	if cb != nil {
		cb()
	}
}
