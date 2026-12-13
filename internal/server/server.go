package server

import (
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// Server wires HTTP routes (/ws, /webhook/*, /healthz) onto an in-memory Hub.
type Server struct {
	cfg      Config
	hub      *Hub
	logger   *slog.Logger
	upgrader websocket.Upgrader
	mux      *http.ServeMux
	now      func() time.Time
}

// New creates a relay HTTP/WebSocket server handler.
func New(cfg Config, logger *slog.Logger) *Server {
	cfg.ApplyDefaults()
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		cfg:    cfg,
		hub:    NewHub(logger),
		logger: logger,
		now:    time.Now,
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
			CheckOrigin: func(*http.Request) bool {
				return true
			},
		},
		mux: http.NewServeMux(),
	}

	s.mux.HandleFunc("/ws", s.handleWS)
	s.mux.HandleFunc("/webhook/github", s.handleGitHubWebhook)
	s.mux.HandleFunc("/webhook/gitlab", s.handleGitLabWebhook)
	s.mux.HandleFunc("/webhook/gitea", s.handleGiteaWebhook)
	s.mux.HandleFunc("/webhook/codeup", s.handleCodeupWebhook)
	s.mux.HandleFunc("/status", s.handleStatus)
	s.mux.HandleFunc("/healthz", s.handleHealthz)
	return s
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

// Hub returns the underlying in-memory Hub for inspection or graceful shutdown.
func (s *Server) Hub() *Hub {
	return s.hub
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	clients, rooms, cached := s.hub.Stats()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"clients": clients,
		"rooms":   rooms,
		"cached":  cached,
	})
}

// handleStatus returns a read-only monitoring snapshot of every connected agent
// and its latest per-repo sync status. Requires the same Bearer token as /ws.
func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.authenticateWS(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	snap := s.hub.Snapshot()
	clients := make(map[string]int, len(snap.Clients))
	for _, c := range snap.Clients {
		clients[c.ClientID]++
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"now":     s.now().Format(time.RFC3339),
		"clients": len(clients),
		"repos":   len(snap.Cache),
		"detail":  snap,
	})
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.authenticateWS(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.logger.Warn("websocket upgrade failed", "remote", r.RemoteAddr, "err", err)
		return
	}

	client := NewClient(s.hub, conn, s.logger, s.cfg.PingInterval(), s.cfg.PongTimeout())
	s.logger.Info("websocket client connected", "remote", r.RemoteAddr)
	client.Run()
}

func (s *Server) authenticateWS(r *http.Request) bool {
	expected := strings.TrimSpace(s.cfg.Auth.WSToken)
	if expected == "" {
		return false
	}
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	const prefix = "Bearer "
	if !strings.HasPrefix(authHeader, prefix) {
		return false
	}
	token := strings.TrimSpace(strings.TrimPrefix(authHeader, prefix))
	return secureStringEqual(token, expected)
}
