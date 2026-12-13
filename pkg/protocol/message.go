// Package protocol defines the WebSocket JSON message envelopes and constants
// shared between git-relay-server and agents per SPEC v1.0 §3.2.
package protocol

import "encoding/json"

// Message types carried in Envelope.Type.
const (
	TypeRegister     = "register"
	TypeSyncNotify   = "sync_notify"
	TypeStatusReport = "status_report"
	TypeError        = "error"
)

// Sync notification sources.
const (
	SourceWebhook = "webhook"
	SourceClient  = "client"
)

// Sync status values reported by agents in StatusReportPayload.Status.
const (
	StatusSynced          = "synced"
	StatusUpToDate        = "up_to_date"
	StatusSkipped         = "skipped"
	StatusConflictAborted = "conflict_aborted"
	StatusError           = "error"
)

// Envelope is the uniform JSON wrapper for all WebSocket business messages.
type Envelope struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// MarshalEnvelope encodes a typed payload into a JSON Envelope.
func MarshalEnvelope(msgType string, payload any) ([]byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return json.Marshal(Envelope{
		Type:    msgType,
		Payload: raw,
	})
}

// RegisterRepo describes one local repository reported by an agent on connect.
type RegisterRepo struct {
	RepoKey    string `json:"repo_key"`
	Hash       string `json:"hash"`
	CommitTime int64  `json:"commit_time"`
}

// RegisterPayload is sent by an agent immediately after connecting or reconnecting.
type RegisterPayload struct {
	ClientID string         `json:"client_id"`
	Repos    []RegisterRepo `json:"repos"`
}

// SyncNotifyPayload is sent by the server to instruct an agent to safely pull a repo.
type SyncNotifyPayload struct {
	RepoKey    string `json:"repo_key"`
	TargetHash string `json:"target_hash"`
	CommitTime int64  `json:"commit_time"`
	Source     string `json:"source"`
}

// StatusReportPayload is sent by an agent after completing a sync attempt.
type StatusReportPayload struct {
	RepoKey    string `json:"repo_key"`
	Hash       string `json:"hash"`
	CommitTime int64  `json:"commit_time"`
	Status     string `json:"status"`
	Message    string `json:"message"`
}

// ErrorPayload carries a protocol-level error from the server.
type ErrorPayload struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
}
