package server

import (
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"git-sync-hub/pkg/protocol"
)

const (
	writeWait      = 10 * time.Second
	maxMessageSize = 1 << 20 // 1 MiB
	sendBufferSize = 64
)

// Client wraps a single WebSocket connection with serialized writePump,
// readPump, heartbeat ping/pong, and slow-consumer eviction per SPEC §3.3 & §5.3.
type Client struct {
	hub          *Hub
	conn         *websocket.Conn
	logger       *slog.Logger
	pingInterval time.Duration
	pongTimeout  time.Duration

	send      chan []byte
	done      chan struct{}
	closeOnce sync.Once

	idMu     sync.RWMutex
	clientID string
}

// NewClient wraps an upgraded websocket connection.
func NewClient(hub *Hub, conn *websocket.Conn, logger *slog.Logger, pingInterval, pongTimeout time.Duration) *Client {
	if logger == nil {
		logger = slog.Default()
	}
	if pingInterval <= 0 {
		pingInterval = 30 * time.Second
	}
	if pongTimeout <= 0 {
		pongTimeout = 90 * time.Second
	}
	return &Client{
		hub:          hub,
		conn:         conn,
		logger:       logger,
		pingInterval: pingInterval,
		pongTimeout:  pongTimeout,
		send:         make(chan []byte, sendBufferSize),
		done:         make(chan struct{}),
		clientID:     conn.RemoteAddr().String(),
	}
}

// ClientID returns the client's reported ID (or remote address before register).
func (c *Client) ClientID() string {
	c.idMu.RLock()
	defer c.idMu.RUnlock()
	return c.clientID
}

func (c *Client) setClientID(id string) {
	if id == "" {
		return
	}
	c.idMu.Lock()
	c.clientID = id
	c.idMu.Unlock()
}

// Send enqueues a message for serialized delivery by writePump.
// If the send buffer is full, the client is evicted as a slow consumer so it
// reconnects and re-aligns cleanly.
func (c *Client) Send(msg []byte) bool {
	select {
	case <-c.done:
		return false
	default:
	}

	select {
	case c.send <- msg:
		return true
	case <-c.done:
		return false
	default:
		c.logger.Warn("evicting slow websocket client", "client_id", c.ClientID())
		c.Close()
		return false
	}
}

// Close terminates the underlying WebSocket connection and stops pumps.
func (c *Client) Close() {
	c.closeOnce.Do(func() {
		close(c.done)
		_ = c.conn.Close()
	})
}

// Run starts writePump in a goroutine and blocks on readPump until the connection ends.
func (c *Client) Run() {
	go c.writePump()
	c.readPump()
}

func (c *Client) readPump() {
	defer func() {
		c.hub.UnregisterClient(c)
		c.Close()
		c.logger.Info("client disconnected", "client_id", c.ClientID())
	}()

	c.conn.SetReadLimit(maxMessageSize)
	_ = c.conn.SetReadDeadline(time.Now().Add(c.pongTimeout))
	c.conn.SetPongHandler(func(string) error {
		return c.conn.SetReadDeadline(time.Now().Add(c.pongTimeout))
	})

	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseNormalClosure) {
				c.logger.Warn("websocket read error", "client_id", c.ClientID(), "err", err)
			}
			return
		}
		// Refresh read deadline on any valid frame as well.
		_ = c.conn.SetReadDeadline(time.Now().Add(c.pongTimeout))
		c.handleMessage(data)
	}
}

func (c *Client) handleMessage(data []byte) {
	var env protocol.Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		c.sendError("invalid_json", "malformed message envelope")
		return
	}

	switch env.Type {
	case protocol.TypeRegister:
		var p protocol.RegisterPayload
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			c.sendError("invalid_payload", "malformed register payload")
			return
		}
		if p.ClientID != "" {
			c.setClientID(p.ClientID)
		}
		c.hub.RegisterClient(c, p.Repos)

	case protocol.TypeStatusReport:
		var p protocol.StatusReportPayload
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			c.sendError("invalid_payload", "malformed status_report payload")
			return
		}
		c.hub.HandleStatusReport(c, p)

	default:
		c.sendError("unknown_type", "unsupported message type: "+env.Type)
	}
}

func (c *Client) sendError(code, msg string) {
	raw, err := protocol.MarshalEnvelope(protocol.TypeError, protocol.ErrorPayload{
		Code:    code,
		Message: msg,
	})
	if err == nil {
		c.Send(raw)
	}
}

func (c *Client) writePump() {
	ticker := time.NewTicker(c.pingInterval)
	defer func() {
		ticker.Stop()
		c.Close()
	}()

	for {
		select {
		case <-c.done:
			return

		case msg := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
				c.logger.Warn("websocket write failed", "client_id", c.ClientID(), "err", err)
				return
			}

		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				c.logger.Warn("websocket ping failed", "client_id", c.ClientID(), "err", err)
				return
			}
		}
	}
}
