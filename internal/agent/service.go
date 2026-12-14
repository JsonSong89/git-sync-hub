package agent

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"git-sync-hub/pkg/protocol"
)

// ServiceSnapshot captures the combined connection and repository states for UI/observers.
type ServiceSnapshot struct {
	Config     Config
	ConfigPath string
	Conn       ConnSnapshot
	Running    bool
	Paused     bool
	Repos      []RepoStatus
}

// Service orchestrates the Agent Manager, WebSocket client, optional fallback
// polling timer, and per-repo auto-push file watchers. Both cmd/agent and the
// MyGo desktop GUI drive it.
type Service struct {
	logger *slog.Logger
	runner *GitRunner

	watchMu sync.Mutex

	mu             sync.RWMutex
	cfg            Config
	configPath     string
	manager        *Manager
	wsClient       *WSClient
	connSnap       ConnSnapshot
	running        bool
	paused         bool
	watchersActive bool
	cancel         context.CancelFunc
	watchCancel    context.CancelFunc
	wg             sync.WaitGroup
	watchWg        sync.WaitGroup
	onChange       func()
}

// NewService creates a Service initialized with cfg and inspects configured repos.
func NewService(cfg Config, configPath string, logger *slog.Logger) *Service {
	cfg.ApplyDefaults()
	if logger == nil {
		logger = slog.Default()
	}
	runner := NewGitRunner(logger)
	s := &Service{
		logger:     logger,
		runner:     runner,
		cfg:        cfg.Clone(),
		configPath: configPath,
		connSnap: ConnSnapshot{
			State:     ConnDisconnected,
			ServerURL: cfg.ServerURL,
		},
	}

	initCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s.manager = NewManager(initCtx, cfg.Repos, runner, logger)
	s.manager.SetCallbacks(s.handleRepoReport, s.emitChange)
	return s
}

// SetOnChange registers a listener invoked whenever connection or repo state updates.
func (s *Service) SetOnChange(fn func()) {
	s.mu.Lock()
	s.onChange = fn
	s.mu.Unlock()
}

// Config returns a copy of the active configuration.
func (s *Service) Config() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Clone()
}

// ConfigPath returns the file path associated with this service's YAML config.
func (s *Service) ConfigPath() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.configPath
}

// Snapshot returns a complete immutable view of the agent's current state.
func (s *Service) Snapshot() ServiceSnapshot {
	s.mu.RLock()
	cfg := s.cfg.Clone()
	cfgPath := s.configPath
	conn := s.connSnap
	running := s.running
	paused := s.paused
	mgr := s.manager
	s.mu.RUnlock()

	var repos []RepoStatus
	if mgr != nil {
		repos = mgr.Snapshots()
	}
	return ServiceSnapshot{
		Config:     cfg,
		ConfigPath: cfgPath,
		Conn:       conn,
		Running:    running,
		Paused:     paused,
		Repos:      repos,
	}
}

// IsPaused reports whether global synchronization (pull & auto-push) is paused.
func (s *Service) IsPaused() bool {
	s.mu.RLock()
	p := s.paused
	s.mu.RUnlock()
	return p
}

// SetPaused globally pauses or resumes automatic pull sync and auto-push watchers.
func (s *Service) SetPaused(paused bool) {
	s.mu.Lock()
	if s.paused == paused {
		s.mu.Unlock()
		return
	}
	s.paused = paused
	s.mu.Unlock()

	s.reconcileWatchers()
	if paused {
		s.logger.Info("global sync paused")
	} else {
		s.logger.Info("global sync resumed")
	}
	s.emitChange()
}

// StartAutoPush enables background auto-push watchers for repos configured with
// auto_push=true (respecting global and per-repo pause flags), even when the
// relay WebSocket connection is not active.
func (s *Service) StartAutoPush() {
	s.mu.Lock()
	s.watchersActive = true
	s.mu.Unlock()
	s.reconcileWatchers()
}

// Start begins the WebSocket client loop, optional fallback poller, and
// auto-push watchers. Calling Start when already running is a no-op.
func (s *Service) Start() {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return
	}
	cfg := s.cfg.Clone()
	mgr := s.manager
	ctx, cancel := context.WithCancel(context.Background())

	ws := NewWSClient(WSClientOptions{
		ServerURL: cfg.ServerURL,
		Token:     cfg.WSToken,
		ClientID:  cfg.ClientID,
		Logger:    s.logger,
		BuildRegister: func(rctx context.Context) []protocol.RegisterRepo {
			return mgr.RegisterRepos(rctx)
		},
		OnNotify: func(n protocol.SyncNotifyPayload) {
			if s.IsPaused() {
				s.logger.Debug("sync_notify ignored (global sync paused)", "repo_key", n.RepoKey)
				return
			}
			matched := mgr.TriggerByKey(ctx, n.RepoKey, "sync_notify:"+n.Source)
			if matched == 0 {
				s.logger.Debug("sync_notify ignored (unknown repo_key)", "repo_key", n.RepoKey)
			}
		},
		OnConnected: func(isReconnect bool) {
			if !cfg.SyncOnReconnect || s.IsPaused() {
				return
			}
			if isReconnect {
				s.logger.Info("triggering sync_on_reconnect check")
				mgr.TriggerAll(ctx, "reconnect")
				return
			}
			// 首次连接也做一次本地检查：既修正冷启动时的分叉，也让服务端
			// 立即拿到本轮 status_report（否则 /status 会有一段“尚未上报”）。
			s.logger.Info("triggering startup sync check")
			mgr.TriggerAll(ctx, "startup")
		},
		OnStateChange: func(snap ConnSnapshot) {
			s.mu.Lock()
			s.connSnap = snap
			s.mu.Unlock()
			s.emitChange()
		},
	})

	s.wsClient = ws
	s.cancel = cancel
	s.running = true
	s.watchersActive = true
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ws.Run(ctx)
	}()

	if cfg.FallbackPollSec > 0 {
		interval := time.Duration(cfg.FallbackPollSec) * time.Second
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if s.IsPaused() {
						continue
					}
					s.logger.Info("fallback poll triggered", "interval_sec", cfg.FallbackPollSec)
					mgr.TriggerAll(ctx, "fallback_poll")
				}
			}
		}()
	}
	s.mu.Unlock()
	s.reconcileWatchers()
	s.emitChange()
}

// StopRelay disconnects from the relay server and stops fallback polling while
// leaving local auto-push watchers intact (use Stop for full shutdown).
func (s *Service) StopRelay() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.wsClient = nil
	s.running = false
	s.connSnap = ConnSnapshot{
		State:     ConnDisconnected,
		ServerURL: s.cfg.ServerURL,
	}
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
	s.emitChange()
}

// Stop disconnects from the relay server, stops all auto-push watchers, and
// waits for background loops and in-flight Git tasks to finish cleanly.
func (s *Service) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	mgr := s.manager
	s.cancel = nil
	s.wsClient = nil
	s.running = false
	s.watchersActive = false
	s.connSnap = ConnSnapshot{
		State:     ConnDisconnected,
		ServerURL: s.cfg.ServerURL,
	}
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
	s.reconcileWatchers()
	if mgr != nil {
		mgr.Wait()
	}
	s.emitChange()
}

// ApplyConfig updates the runtime config, persists it if configPath is set,
// re-inspects repositories, and restores running loops and auto-push watchers.
func (s *Service) ApplyConfig(cfg Config, save bool) error {
	cfg.ApplyDefaults()

	s.mu.RLock()
	wasRunning := s.running
	wasWatchersActive := s.watchersActive
	cfgPath := s.configPath
	s.mu.RUnlock()

	if save && cfgPath != "" {
		if err := SaveConfig(cfgPath, cfg); err != nil {
			return err
		}
	}

	s.Stop()

	initCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	s.mu.Lock()
	s.cfg = cfg.Clone()
	s.connSnap.ServerURL = cfg.ServerURL
	mgr := s.manager
	s.mu.Unlock()

	mgr.LoadRepos(initCtx, cfg.Repos)

	if wasRunning {
		s.Start()
	} else if wasWatchersActive {
		s.StartAutoPush()
		s.emitChange()
	} else {
		s.emitChange()
	}
	return nil
}

// SetRepoPaused toggles a single repository's paused state in place (saving
// config if configPath is set) without disconnecting the relay WebSocket.
func (s *Service) SetRepoPaused(idx int, paused bool) error {
	s.mu.Lock()
	if idx < 0 || idx >= len(s.cfg.Repos) {
		s.mu.Unlock()
		return nil
	}
	nextCfg := s.cfg.Clone()
	nextCfg.Repos[idx].Paused = paused
	cfgPath := s.configPath
	mgr := s.manager
	s.mu.Unlock()

	if cfgPath != "" {
		if err := SaveConfig(cfgPath, nextCfg); err != nil {
			return err
		}
	}

	s.mu.Lock()
	if idx < len(s.cfg.Repos) {
		s.cfg.Repos[idx].Paused = paused
	}
	s.mu.Unlock()

	if mgr != nil {
		mgr.SetRepoPaused(idx, paused)
	}
	s.reconcileWatchers()
	s.emitChange()
	return nil
}

// PushRepo triggers a manual safe auto-commit & push on the repository at index idx.
func (s *Service) PushRepo(idx int) bool {
	s.mu.RLock()
	mgr := s.manager
	s.mu.RUnlock()
	if mgr == nil {
		return false
	}
	return mgr.TriggerPushByIndex(context.Background(), idx, "manual_push")
}

func (s *Service) reconcileWatchers() {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()

	s.mu.Lock()
	oldCancel := s.watchCancel
	s.watchCancel = nil
	s.mu.Unlock()

	if oldCancel != nil {
		oldCancel()
		s.watchWg.Wait()
	}

	s.mu.Lock()
	if !s.watchersActive || s.paused {
		s.mu.Unlock()
		return
	}
	repos := append([]RepoConfig(nil), s.cfg.Repos...)
	mgr := s.manager
	if mgr == nil || len(repos) == 0 {
		s.mu.Unlock()
		return
	}
	watchCtx, cancel := context.WithCancel(context.Background())
	s.watchCancel = cancel

	for i, rc := range repos {
		if !rc.AutoPush || rc.Paused || rc.Path == "" {
			continue
		}
		idx := i
		repoPath := rc.Path
		delay := rc.EffectiveAutoPushDelay()
		s.watchWg.Add(1)
		go func() {
			defer s.watchWg.Done()
			watchRepoChanges(watchCtx, repoPath, delay, s.logger, watchCallbacks{
				isSuppressed: func() bool {
					return s.IsPaused() || mgr.IsRepoSuppressed(idx)
				},
				onScheduled: func(nextAt time.Time) {
					mgr.SetNextPushAt(idx, nextAt)
				},
				onFire: func() {
					if s.IsPaused() {
						return
					}
					mgr.TriggerPushByIndex(watchCtx, idx, "auto_push")
				},
			})
		}()
	}
	s.mu.Unlock()
}

// SyncRepo triggers a manual safe sync on the repository at index idx.
func (s *Service) SyncRepo(idx int) bool {
	s.mu.RLock()
	mgr := s.manager
	s.mu.RUnlock()
	if mgr == nil {
		return false
	}
	return mgr.TriggerByIndex(context.Background(), idx, "manual")
}

// SyncAll triggers a manual safe sync across all configured repositories.
func (s *Service) SyncAll() {
	s.mu.RLock()
	mgr := s.manager
	s.mu.RUnlock()
	if mgr == nil {
		return
	}
	mgr.TriggerAll(context.Background(), "manual_all")
}

// InspectRepo inspects an arbitrary repository config without mutating state (used by UI preview/add).
func (s *Service) InspectRepo(ctx context.Context, cfg RepoConfig) (RepoInfo, error) {
	return s.runner.Inspect(ctx, cfg)
}

func (s *Service) handleRepoReport(report protocol.StatusReportPayload) {
	s.mu.RLock()
	ws := s.wsClient
	s.mu.RUnlock()
	if ws != nil {
		ws.SendStatusReport(report)
	}
}

func (s *Service) emitChange() {
	s.mu.RLock()
	cb := s.onChange
	s.mu.RUnlock()
	if cb != nil {
		cb()
	}
}
