package server

import (
	"log/slog"
	"sync"

	"git-sync-hub/pkg/protocol"
)

// StateSource indicates how a cached RepoState was established.
type StateSource string

const (
	// SourceWebhook is the authoritative state established by a Git platform push webhook.
	SourceWebhook StateSource = protocol.SourceWebhook
	// SourceClient is a heuristic state reported by a connecting agent (used for cold-start recovery).
	SourceClient StateSource = protocol.SourceClient
)

// RepoState holds the latest known commit hash and committer timestamp for a repo_key in memory.
type RepoState struct {
	Hash       string
	CommitTime int64
	Source     StateSource
}

// Sender is the minimal interface Hub needs to deliver a message to a connected client.
type Sender interface {
	ClientID() string
	Send(msg []byte) bool
}

// Hub maintains in-memory repo rooms, client subscriptions, and the stateless
// dual-layer alignment state machine per SPEC v1.0 §4.1.
type Hub struct {
	mu      sync.Mutex
	logger  *slog.Logger
	cache   map[string]RepoState
	rooms   map[string]map[Sender]string // repo_key -> client -> client's last known hash
	clients map[Sender]map[string]struct{}
}

// NewHub constructs an empty in-memory Hub.
func NewHub(logger *slog.Logger) *Hub {
	if logger == nil {
		logger = slog.Default()
	}
	return &Hub{
		logger:  logger,
		cache:   make(map[string]RepoState),
		rooms:   make(map[string]map[Sender]string),
		clients: make(map[Sender]map[string]struct{}),
	}
}

type queuedSend struct {
	target Sender
	data   []byte
}

// HandleWebhook applies Rule A: unconditionally overwrites cache[repoKey] with
// SourceWebhook and broadcasts sync_notify to every subscribed client whose
// recorded hash differs from newHash. Returns the number of notified clients.
func (h *Hub) HandleWebhook(repoKey, newHash string, newTime int64) int {
	if repoKey == "" || newHash == "" {
		return 0
	}

	state := RepoState{
		Hash:       newHash,
		CommitTime: newTime,
		Source:     SourceWebhook,
	}

	payload, err := protocol.MarshalEnvelope(protocol.TypeSyncNotify, protocol.SyncNotifyPayload{
		RepoKey:    repoKey,
		TargetHash: state.Hash,
		CommitTime: state.CommitTime,
		Source:     string(state.Source),
	})
	if err != nil {
		h.logger.Error("marshal webhook sync_notify failed", "repo_key", repoKey, "err", err)
		return 0
	}

	h.mu.Lock()
	h.cache[repoKey] = state
	var sends []queuedSend
	if room := h.rooms[repoKey]; len(room) > 0 {
		for client, clientHash := range room {
			if clientHash != newHash {
				sends = append(sends, queuedSend{target: client, data: payload})
			}
		}
	}
	h.mu.Unlock()

	for _, s := range sends {
		s.target.Send(s.data)
	}

	h.logger.Info("webhook processed",
		"repo_key", repoKey,
		"hash", shortHash(newHash),
		"commit_time", newTime,
		"notified", len(sends),
	)
	return len(sends)
}

// RegisterClient applies Rule B: subscribes the client to every reported repo_key
// and evaluates the alignment decision table.
func (h *Hub) RegisterClient(c Sender, repos []protocol.RegisterRepo) {
	if c == nil {
		return
	}

	var sends []queuedSend

	h.mu.Lock()
	// Clean any prior subscriptions for this connection in case of re-register.
	h.detachClientLocked(c)
	subSet := make(map[string]struct{}, len(repos))
	h.clients[c] = subSet

	for _, r := range repos {
		if r.RepoKey == "" {
			continue
		}
		subSet[r.RepoKey] = struct{}{}
		room, ok := h.rooms[r.RepoKey]
		if !ok {
			room = make(map[Sender]string)
			h.rooms[r.RepoKey] = room
		}
		room[c] = r.Hash

		cached, exists := h.cache[r.RepoKey]
		if !exists {
			// Cache empty -> initialize with client heuristic state, no notification.
			h.cache[r.RepoKey] = RepoState{
				Hash:       r.Hash,
				CommitTime: r.CommitTime,
				Source:     SourceClient,
			}
			continue
		}

		if r.Hash == cached.Hash {
			// Already aligned -> no notification.
			continue
		}

		switch cached.Source {
		case SourceWebhook:
			// Webhook is authoritative: unicast to current client only, keep cache unchanged.
			if msg, err := marshalNotify(r.RepoKey, cached); err == nil {
				sends = append(sends, queuedSend{target: c, data: msg})
			}

		default: // SourceClient
			switch {
			case r.CommitTime < cached.CommitTime:
				// Current client is older -> unicast to current client.
				if msg, err := marshalNotify(r.RepoKey, cached); err == nil {
					sends = append(sends, queuedSend{target: c, data: msg})
				}

			case r.CommitTime > cached.CommitTime:
				// Current client is newer (e.g., server cold restart) -> update cache and
				// broadcast to all OTHER clients in the room with a different hash.
				updated := RepoState{
					Hash:       r.Hash,
					CommitTime: r.CommitTime,
					Source:     SourceClient,
				}
				h.cache[r.RepoKey] = updated
				if msg, err := marshalNotify(r.RepoKey, updated); err == nil {
					for peer, peerHash := range room {
						if peer != c && peerHash != updated.Hash {
							sends = append(sends, queuedSend{target: peer, data: msg})
						}
					}
				}

			default: // r.CommitTime == cached.CommitTime && r.Hash != cached.Hash
				// Rare timestamp tie with different hash -> unicast to current client to verify with origin.
				if msg, err := marshalNotify(r.RepoKey, cached); err == nil {
					sends = append(sends, queuedSend{target: c, data: msg})
				}
			}
		}
	}
	h.mu.Unlock()

	for _, s := range sends {
		s.target.Send(s.data)
	}

	h.logger.Info("client registered",
		"client_id", c.ClientID(),
		"repos", len(repos),
		"notifications", len(sends),
	)
}

// HandleStatusReport applies Rule C: updates the server's record of the client's
// hash and optionally advances a SourceClient cache entry when status=="synced"
// with a newer commit_time, without ever triggering a secondary broadcast.
func (h *Hub) HandleStatusReport(c Sender, report protocol.StatusReportPayload) {
	if c == nil || report.RepoKey == "" {
		return
	}

	h.mu.Lock()
	if room, ok := h.rooms[report.RepoKey]; ok {
		if _, subscribed := room[c]; subscribed && report.Hash != "" {
			room[c] = report.Hash
		}
	}
	if report.Status == protocol.StatusSynced && report.Hash != "" {
		if cached, ok := h.cache[report.RepoKey]; ok && cached.Source == SourceClient && report.CommitTime > cached.CommitTime {
			h.cache[report.RepoKey] = RepoState{
				Hash:       report.Hash,
				CommitTime: report.CommitTime,
				Source:     SourceClient,
			}
		}
	}
	h.mu.Unlock()

	h.logger.Info("status report received",
		"client_id", c.ClientID(),
		"repo_key", report.RepoKey,
		"status", report.Status,
		"hash", shortHash(report.Hash),
		"message", report.Message,
	)
}

// UnregisterClient removes a disconnected client from all subscribed rooms.
func (h *Hub) UnregisterClient(c Sender) {
	if c == nil {
		return
	}
	h.mu.Lock()
	h.detachClientLocked(c)
	h.mu.Unlock()
}

func (h *Hub) detachClientLocked(c Sender) {
	subSet, ok := h.clients[c]
	if !ok {
		return
	}
	for key := range subSet {
		if room, exists := h.rooms[key]; exists {
			delete(room, c)
			if len(room) == 0 {
				delete(h.rooms, key)
			}
		}
	}
	delete(h.clients, c)
}

// RepoState returns the cached state for repoKey, if present.
func (h *Hub) RepoState(repoKey string) (RepoState, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st, ok := h.cache[repoKey]
	return st, ok
}

// Stats returns counts of connected clients, active rooms, and cached repo states.
func (h *Hub) Stats() (clients, rooms, cached int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients), len(h.rooms), len(h.cache)
}

// CloseAll disconnects all currently registered clients by invoking closer on each.
func (h *Hub) CloseAll() {
	h.mu.Lock()
	list := make([]Sender, 0, len(h.clients))
	for c := range h.clients {
		list = append(list, c)
	}
	h.mu.Unlock()

	for _, s := range list {
		if cl, ok := s.(*Client); ok {
			cl.Close()
		}
	}
}

func marshalNotify(repoKey string, st RepoState) ([]byte, error) {
	return protocol.MarshalEnvelope(protocol.TypeSyncNotify, protocol.SyncNotifyPayload{
		RepoKey:    repoKey,
		TargetHash: st.Hash,
		CommitTime: st.CommitTime,
		Source:     string(st.Source),
	})
}

func shortHash(h string) string {
	if len(h) > 8 {
		return h[:8]
	}
	return h
}
