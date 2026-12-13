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
	Repos      []RepoStatus
}

// Service orchestrates the Agent Manager, WebSocket client, and optional
// fallback polling timer. Both cmd/agent and the MyGo desktop GUI drive it.
type Service struct {
	logger *slog.Logger
	runner *GitRunner

	mu         sync.RWMutex
	cfg        Config
	configPath string
	manager    *Manager
	wsClient   *WSClient
	connSnap   ConnSnapshot
	running    bool
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	onChange   func()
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
		Repos:      repos,
	}
}

// Start begins the WebSocket client loop and optional fallback poller.
// Calling Start when already running is a no-op.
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
			matched := mgr.TriggerByKey(ctx, n.RepoKey, "sync_notify:"+n.Source)
			if matched == 0 {
				s.logger.Debug("sync_notify ignored (unknown repo_key)", "repo_key", n.RepoKey)
			}
		},
		OnConnected: func(isReconnect bool) {
			if !cfg.SyncOnReconnect {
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
					s.logger.Info("fallback poll triggered", "interval_sec", cfg.FallbackPollSec)
					mgr.TriggerAll(ctx, "fallback_poll")
				}
			}
		}()
	}
	s.mu.Unlock()
	s.emitChange()
}

// Stop disconnects from the relay server and waits for background loops and
// in-flight Git sync tasks to finish cleanly.
func (s *Service) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	mgr := s.manager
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
	if mgr != nil {
		mgr.Wait()
	}
	s.emitChange()
}

// ApplyConfig updates the runtime config, persists it if configPath is set,
// re-inspects repositories, and reconnects if the service was running.
func (s *Service) ApplyConfig(cfg Config, save bool) error {
	cfg.ApplyDefaults()

	s.mu.RLock()
	wasRunning := s.running
	cfgPath := s.configPath
	s.mu.RUnlock()

	if save && cfgPath != "" {
		if err := SaveConfig(cfgPath, cfg); err != nil {
			return err
		}
	}

	if wasRunning {
		s.Stop()
	}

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
	} else {
		s.emitChange()
	}
	return nil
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
