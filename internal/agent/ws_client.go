package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"git-sync-hub/pkg/protocol"
)

// ConnState describes the WebSocket client's connection lifecycle.
type ConnState string

const (
	ConnDisconnected ConnState = "disconnected"
	ConnConnecting   ConnState = "connecting"
	ConnConnected    ConnState = "connected"
	ConnReconnecting ConnState = "reconnecting"
)

// ConnSnapshot is an immutable view of the WebSocket connection status.
type ConnSnapshot struct {
	State          ConnState
	ServerURL      string
	LastError      string
	ConnectedSince time.Time
	Attempts       int
}

const (
	wsReadTimeout      = 95 * time.Second
	wsWriteTimeout     = 10 * time.Second
	wsDialTimeout      = 15 * time.Second
	wsBackoffBase      = 1 * time.Second
	wsBackoffMax       = 30 * time.Second
	wsSendQueueSize    = 64
	wsJitterLowerBound = 0.8
	wsJitterSpan       = 0.4 // [0.8, 1.2) => ±20%
)

// WSClient maintains a persistent, auto-reconnecting WebSocket connection to
// git-relay-server per SPEC v1.0 §3.2 & §3.3.
type WSClient struct {
	serverURL string
	token     string
	clientID  string
	logger    *slog.Logger

	buildRegister func(ctx context.Context) []protocol.RegisterRepo
	onNotify      func(protocol.SyncNotifyPayload)
	onConnected   func(isReconnect bool)
	onStateChange func(ConnSnapshot)

	mu             sync.RWMutex
	state          ConnState
	lastErr        string
	connectedSince time.Time
	attempts       int
	activeSend     chan []byte
	activeDone     chan struct{}
}

// WSClientOptions configures a WSClient instance.
type WSClientOptions struct {
	ServerURL     string
	Token         string
	ClientID      string
	Logger        *slog.Logger
	BuildRegister func(ctx context.Context) []protocol.RegisterRepo
	OnNotify      func(protocol.SyncNotifyPayload)
	OnConnected   func(isReconnect bool)
	OnStateChange func(ConnSnapshot)
}

// NewWSClient constructs a WSClient ready to Run.
func NewWSClient(opts WSClientOptions) *WSClient {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &WSClient{
		serverURL:     opts.ServerURL,
		token:         opts.Token,
		clientID:      opts.ClientID,
		logger:        logger,
		buildRegister: opts.BuildRegister,
		onNotify:      opts.OnNotify,
		onConnected:   opts.OnConnected,
		onStateChange: opts.OnStateChange,
		state:         ConnDisconnected,
	}
}

// Snapshot returns the current connection state.
func (c *WSClient) Snapshot() ConnSnapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return ConnSnapshot{
		State:          c.state,
		ServerURL:      c.serverURL,
		LastError:      c.lastErr,
		ConnectedSince: c.connectedSince,
		Attempts:       c.attempts,
	}
}

// SendStatusReport queues a status_report message if currently connected.
func (c *WSClient) SendStatusReport(report protocol.StatusReportPayload) bool {
	raw, err := protocol.MarshalEnvelope(protocol.TypeStatusReport, report)
	if err != nil {
		c.logger.Error("marshal status_report failed", "err", err)
		return false
	}
	return c.enqueue(raw)
}

func (c *WSClient) enqueue(data []byte) bool {
	c.mu.RLock()
	ch := c.activeSend
	done := c.activeDone
	c.mu.RUnlock()
	if ch == nil || done == nil {
		return false
	}

	select {
	case <-done:
		return false
	default:
	}

	select {
	case ch <- data:
		return true
	case <-done:
		return false
	default:
		c.logger.Warn("agent websocket send buffer full, dropping message")
		return false
	}
}

// Run connects and stays connected with exponential backoff until ctx is canceled.
func (c *WSClient) Run(ctx context.Context) {
	backoff := wsBackoffBase
	connectedBefore := false
	attempt := 0

	defer func() {
		c.setState(ConnDisconnected, "", time.Time{}, 0)
	}()

	for {
		if ctx.Err() != nil {
			return
		}

		attempt++
		if connectedBefore {
			c.setState(ConnReconnecting, c.lastError(), time.Time{}, attempt)
		} else {
			c.setState(ConnConnecting, "", time.Time{}, attempt)
		}

		err, established := c.connectAndServe(ctx, connectedBefore)
		if ctx.Err() != nil {
			return
		}

		if established {
			connectedBefore = true
			backoff = wsBackoffBase
			attempt = 0
		}

		errMsg := ""
		if err != nil {
			errMsg = err.Error()
		}
		wait := applyJitter(backoff)
		c.setState(ConnReconnecting, errMsg, time.Time{}, attempt)
		c.logger.Warn("websocket disconnected, scheduling reconnect",
			"server", c.serverURL,
			"err", errMsg,
			"retry_in", wait.Round(time.Millisecond),
		)

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}

		backoff *= 2
		if backoff > wsBackoffMax {
			backoff = wsBackoffMax
		}
	}
}

func (c *WSClient) connectAndServe(ctx context.Context, isReconnect bool) (err error, established bool) {
	if c.serverURL == "" {
		return errors.New("server_url is empty"), false
	}

	dialCtx, dialCancel := context.WithTimeout(ctx, wsDialTimeout)
	defer dialCancel()

	headers := http.Header{}
	if c.token != "" {
		headers.Set("Authorization", "Bearer "+c.token)
	}

	dialer := websocket.Dialer{
		Proxy:            http.ProxyFromEnvironment,
		HandshakeTimeout: wsDialTimeout,
	}
	conn, resp, err := dialer.DialContext(dialCtx, c.serverURL, headers)
	if err != nil {
		if resp != nil {
			_ = resp.Body.Close()
			return fmt.Errorf("dial %s (HTTP %d): %w", c.serverURL, resp.StatusCode, err), false
		}
		return fmt.Errorf("dial %s: %w", c.serverURL, err), false
	}
	if resp != nil {
		_ = resp.Body.Close()
	}

	sendCh := make(chan []byte, wsSendQueueSize)
	doneCh := make(chan struct{})
	var closeOnce sync.Once
	closeSession := func() {
		closeOnce.Do(func() {
			close(doneCh)
			_ = conn.Close()
		})
	}

	c.mu.Lock()
	c.activeSend = sendCh
	c.activeDone = doneCh
	c.mu.Unlock()

	defer func() {
		closeSession()
		c.mu.Lock()
		if c.activeSend == sendCh {
			c.activeSend = nil
			c.activeDone = nil
		}
		c.mu.Unlock()
	}()

	// Close websocket immediately when parent ctx is canceled.
	go func() {
		select {
		case <-ctx.Done():
			closeSession()
		case <-doneCh:
		}
	}()

	// Heartbeat monitoring: server pings every 30s; refresh deadline on Ping and send Pong.
	_ = conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
	conn.SetPingHandler(func(appData string) error {
		_ = conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
		return conn.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(wsWriteTimeout))
	})

	// Build and send initial register envelope before starting read loop.
	var repos []protocol.RegisterRepo
	if c.buildRegister != nil {
		repos = c.buildRegister(ctx)
	}
	regRaw, err := protocol.MarshalEnvelope(protocol.TypeRegister, protocol.RegisterPayload{
		ClientID: c.clientID,
		Repos:    repos,
	})
	if err != nil {
		return fmt.Errorf("marshal register: %w", err), false
	}

	_ = conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	if err := conn.WriteMessage(websocket.TextMessage, regRaw); err != nil {
		return fmt.Errorf("send register: %w", err), false
	}

	established = true
	c.setState(ConnConnected, "", time.Now(), 0)
	c.logger.Info("connected to relay server",
		"server", c.serverURL,
		"client_id", c.clientID,
		"repos", len(repos),
		"reconnect", isReconnect,
	)

	if c.onConnected != nil {
		c.onConnected(isReconnect)
	}

	// Single serialized writer goroutine.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer closeSession()
		for {
			select {
			case <-doneCh:
				return
			case msg := <-sendCh:
				_ = conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
				if werr := conn.WriteMessage(websocket.TextMessage, msg); werr != nil {
					c.logger.Warn("websocket write error", "err", werr)
					return
				}
			}
		}
	}()

	// Read loop.
	var readErr error
	for {
		_, data, rerr := conn.ReadMessage()
		if rerr != nil {
			readErr = rerr
			break
		}
		_ = conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
		c.handleIncoming(data)
	}

	closeSession()
	wg.Wait()
	return readErr, established
}

func (c *WSClient) handleIncoming(data []byte) {
	var env protocol.Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		c.logger.Warn("invalid server message", "err", err)
		return
	}

	switch env.Type {
	case protocol.TypeSyncNotify:
		var p protocol.SyncNotifyPayload
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			c.logger.Warn("invalid sync_notify payload", "err", err)
			return
		}
		c.logger.Info("received sync_notify",
			"repo_key", p.RepoKey,
			"target_hash", shortHash(p.TargetHash),
			"source", p.Source,
		)
		if c.onNotify != nil {
			c.onNotify(p)
		}

	case protocol.TypeError:
		var p protocol.ErrorPayload
		if err := json.Unmarshal(env.Payload, &p); err == nil {
			c.logger.Warn("server reported error", "code", p.Code, "message", p.Message)
		}

	default:
		c.logger.Debug("ignoring unknown message type", "type", env.Type)
	}
}

func (c *WSClient) setState(state ConnState, lastErr string, since time.Time, attempts int) {
	c.mu.Lock()
	c.state = state
	c.lastErr = lastErr
	c.connectedSince = since
	c.attempts = attempts
	snap := ConnSnapshot{
		State:          c.state,
		ServerURL:      c.serverURL,
		LastError:      c.lastErr,
		ConnectedSince: c.connectedSince,
		Attempts:       c.attempts,
	}
	cb := c.onStateChange
	c.mu.Unlock()

	if cb != nil {
		cb(snap)
	}
}

func (c *WSClient) lastError() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lastErr
}

func applyJitter(d time.Duration) time.Duration {
	factor := wsJitterLowerBound + rand.Float64()*wsJitterSpan
	return time.Duration(float64(d) * factor)
}
