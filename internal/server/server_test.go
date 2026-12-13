package server

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"git-sync-hub/pkg/giturl"
	"git-sync-hub/pkg/protocol"
)

type fakeSender struct {
	id   string
	mu   sync.Mutex
	msgs [][]byte
}

func (f *fakeSender) ClientID() string { return f.id }
func (f *fakeSender) Send(b []byte) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := append([]byte(nil), b...)
	f.msgs = append(f.msgs, cp)
	return true
}

func (f *fakeSender) popNotifies(t *testing.T) []protocol.SyncNotifyPayload {
	t.Helper()
	f.mu.Lock()
	raw := f.msgs
	f.msgs = nil
	f.mu.Unlock()
	out := make([]protocol.SyncNotifyPayload, 0, len(raw))
	for _, m := range raw {
		var env protocol.Envelope
		if err := json.Unmarshal(m, &env); err != nil {
			t.Fatalf("unmarshal envelope: %v", err)
		}
		if env.Type != protocol.TypeSyncNotify {
			t.Fatalf("unexpected msg type %q", env.Type)
		}
		var p protocol.SyncNotifyPayload
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			t.Fatalf("unmarshal sync_notify: %v", err)
		}
		out = append(out, p)
	}
	return out
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestHubAlignmentDecisionTable(t *testing.T) {
	hub := NewHub(discardLogger())
	key := giturl.RepoKey("https://github.com/org/repo.git", "main")

	// 1. Empty cache -> writes SourceClient, no notification.
	c1 := &fakeSender{id: "c1"}
	hub.RegisterClient(c1, []protocol.RegisterRepo{{RepoKey: key, Hash: "h1", CommitTime: 100}})
	if got := c1.popNotifies(t); len(got) != 0 {
		t.Fatalf("expected 0 notifies on empty cache, got %+v", got)
	}
	st, ok := hub.RepoState(key)
	if !ok || st.Hash != "h1" || st.Source != SourceClient {
		t.Fatalf("unexpected cache state: %+v ok=%v", st, ok)
	}

	// 2. Same hash -> aligned, no notification.
	c2 := &fakeSender{id: "c2"}
	hub.RegisterClient(c2, []protocol.RegisterRepo{{RepoKey: key, Hash: "h1", CommitTime: 100}})
	if got := c2.popNotifies(t); len(got) != 0 {
		t.Fatalf("expected 0 notifies for aligned client, got %+v", got)
	}

	// 3. SourceClient + cTime < cache.CommitTime -> unicast to older client only.
	cOld := &fakeSender{id: "cOld"}
	hub.RegisterClient(cOld, []protocol.RegisterRepo{{RepoKey: key, Hash: "h0", CommitTime: 50}})
	if got := cOld.popNotifies(t); len(got) != 1 || got[0].TargetHash != "h1" {
		t.Fatalf("expected unicast h1 to cOld, got %+v", got)
	}
	if got := c1.popNotifies(t); len(got) != 0 {
		t.Fatalf("c1 should not be notified, got %+v", got)
	}

	// 4. SourceClient + cTime == cache.CommitTime && hash != cache.Hash -> unicast to current client.
	cTie := &fakeSender{id: "cTie"}
	hub.RegisterClient(cTie, []protocol.RegisterRepo{{RepoKey: key, Hash: "h1b", CommitTime: 100}})
	if got := cTie.popNotifies(t); len(got) != 1 || got[0].TargetHash != "h1" {
		t.Fatalf("expected unicast h1 on tie, got %+v", got)
	}

	// 5. SourceClient + cTime > cache.CommitTime -> update cache & broadcast to OTHER outdated clients.
	cNew := &fakeSender{id: "cNew"}
	hub.RegisterClient(cNew, []protocol.RegisterRepo{{RepoKey: key, Hash: "h2", CommitTime: 200}})
	if got := cNew.popNotifies(t); len(got) != 0 {
		t.Fatalf("newer client should not receive self-notify, got %+v", got)
	}
	for _, peer := range []*fakeSender{c1, c2, cOld, cTie} {
		if got := peer.popNotifies(t); len(got) != 1 || got[0].TargetHash != "h2" {
			t.Fatalf("peer %s expected notify h2, got %+v", peer.id, got)
		}
	}

	// 6. Rule C: status_report updates client hash and advances SourceClient cache without broadcast.
	hub.HandleStatusReport(c1, protocol.StatusReportPayload{
		RepoKey:    key,
		Hash:       "h3",
		CommitTime: 300,
		Status:     protocol.StatusSynced,
	})
	if st, _ := hub.RepoState(key); st.Hash != "h3" || st.CommitTime != 300 {
		t.Fatalf("expected SourceClient cache updated to h3, got %+v", st)
	}
	if got := c2.popNotifies(t); len(got) != 0 {
		t.Fatalf("status_report must never broadcast, got %+v", got)
	}

	// 7. Rule A: Webhook unconditionally overwrites cache and notifies outdated clients only.
	n := hub.HandleWebhook(key, "h4", 250) // even if commit_time < 300, webhook wins
	if n != 5 {                            // c1(h3), c2(h1), cOld(h0), cTie(h1b), cNew(h2)
		t.Fatalf("webhook notified = %d, want 5", n)
	}
	for _, c := range []*fakeSender{c1, c2, cOld, cTie, cNew} {
		got := c.popNotifies(t)
		if len(got) != 1 || got[0].TargetHash != "h4" || got[0].Source != protocol.SourceWebhook {
			t.Fatalf("client %s got %+v", c.id, got)
		}
	}

	// 8. SourceWebhook authority: newer-timestamp client still gets unicast webhook hash, cache untouched.
	cFuture := &fakeSender{id: "cFuture"}
	hub.RegisterClient(cFuture, []protocol.RegisterRepo{{RepoKey: key, Hash: "h999", CommitTime: 99999}})
	if got := cFuture.popNotifies(t); len(got) != 1 || got[0].TargetHash != "h4" {
		t.Fatalf("webhook authority failed, got %+v", got)
	}
	if st, _ := hub.RepoState(key); st.Hash != "h4" || st.Source != SourceWebhook {
		t.Fatalf("webhook cache should not be overwritten by client, got %+v", st)
	}
}

func signHMAC(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func TestWebhooksAndWSEndToEnd(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Auth.WSToken = "secret-ws-token"
	cfg.Webhooks.GitHubSecret = "gh-secret"
	cfg.Webhooks.GitLabToken = "gl-token"
	cfg.Webhooks.GiteaSecret = "gt-secret"

	srv := New(cfg, discardLogger())
	ts := httptest.NewServer(srv)
	defer ts.Close()

	// Health check
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz failed: status=%v err=%v", resp, err)
	}
	resp.Body.Close()

	// WS unauthorized without token
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	if _, r, err := websocket.DefaultDialer.Dial(wsURL, nil); err == nil || r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got err=%v resp=%v", err, r)
	}

	// WS authorized
	hdr := http.Header{"Authorization": []string{"Bearer " + cfg.Auth.WSToken}}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("ws dial failed: %v", err)
	}
	defer conn.Close()

	repoKey := giturl.RepoKey("git@GitHub.com:Org/Repo.git", "main")
	regMsg, _ := protocol.MarshalEnvelope(protocol.TypeRegister, protocol.RegisterPayload{
		ClientID: "test-agent-1",
		Repos: []protocol.RegisterRepo{{
			RepoKey:    repoKey,
			Hash:       "1111111111111111111111111111111111111111",
			CommitTime: 1700000000,
		}},
	})
	if err := conn.WriteMessage(websocket.TextMessage, regMsg); err != nil {
		t.Fatalf("send register: %v", err)
	}

	// Wait briefly until server processes registration
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		clients, rooms, _ := srv.Hub().Stats()
		if clients == 1 && rooms == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// GitHub Webhook: bad signature -> 401
	ghBody := []byte(`{"ref":"refs/heads/main","after":"2222222222222222222222222222222222222222","head_commit":{"timestamp":"2026-01-02T03:04:05Z"},"repository":{"clone_url":"https://github.com/org/repo.git"}}`)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/webhook/github", bytes.NewReader(ghBody))
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-Hub-Signature-256", "sha256=deadbeef")
	r, err := http.DefaultClient.Do(req)
	if err != nil || r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad gh sig, got %v %v", r, err)
	}
	r.Body.Close()

	// GitHub Webhook: valid signature -> client receives sync_notify
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/webhook/github", bytes.NewReader(ghBody))
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-Hub-Signature-256", "sha256="+signHMAC(ghBody, cfg.Webhooks.GitHubSecret))
	r, err = http.DefaultClient.Do(req)
	if err != nil || r.StatusCode != http.StatusOK {
		t.Fatalf("valid gh webhook failed: %v %v", r, err)
	}
	r.Body.Close()

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, msg, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read sync_notify: %v", err)
	}
	var env protocol.Envelope
	if err := json.Unmarshal(msg, &env); err != nil || env.Type != protocol.TypeSyncNotify {
		t.Fatalf("unexpected ws msg: %s err=%v", string(msg), err)
	}
	var notify protocol.SyncNotifyPayload
	_ = json.Unmarshal(env.Payload, &notify)
	if notify.RepoKey != repoKey || notify.TargetHash != "2222222222222222222222222222222222222222" {
		t.Fatalf("unexpected notify: %+v", notify)
	}

	// GitLab Webhook: tag push ignored, branch delete ignored, branch push accepted
	glTag := []byte(`{"object_kind":"push","ref":"refs/tags/v1.0.0","after":"3333333333333333333333333333333333333333","project":{"git_http_url":"https://github.com/org/repo.git"}}`)
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/webhook/gitlab", bytes.NewReader(glTag))
	req.Header.Set("X-Gitlab-Token", cfg.Webhooks.GitLabToken)
	r, _ = http.DefaultClient.Do(req)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("gitlab tag status = %d", r.StatusCode)
	}
	r.Body.Close()
	if st, _ := srv.Hub().RepoState(repoKey); st.Hash == "3333333333333333333333333333333333333333" {
		t.Fatalf("tag push must be ignored")
	}

	// Gitea Webhook: branch delete ignored
	gtDel := []byte(`{"ref":"refs/heads/main","after":"0000000000000000000000000000000000000000","repository":{"clone_url":"https://github.com/org/repo.git"}}`)
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/webhook/gitea", bytes.NewReader(gtDel))
	req.Header.Set("X-Gitea-Event", "push")
	req.Header.Set("X-Gitea-Signature", signHMAC(gtDel, cfg.Webhooks.GiteaSecret))
	r, _ = http.DefaultClient.Do(req)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("gitea delete status = %d", r.StatusCode)
	}
	r.Body.Close()
	if st, _ := srv.Hub().RepoState(repoKey); st.Hash == zeroSHA {
		t.Fatalf("branch delete must be ignored")
	}

	// Gitea Webhook: valid push updates cache
	gtPush := []byte(`{"ref":"refs/heads/main","after":"4444444444444444444444444444444444444444","repository":{"ssh_url":"git@github.com:org/repo.git"}}`)
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/webhook/gitea", bytes.NewReader(gtPush))
	req.Header.Set("X-Gitea-Event", "push")
	req.Header.Set("X-Gitea-Signature", signHMAC(gtPush, cfg.Webhooks.GiteaSecret))
	r, _ = http.DefaultClient.Do(req)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("gitea push status = %d", r.StatusCode)
	}
	r.Body.Close()
	if st, _ := srv.Hub().RepoState(repoKey); st.Hash != "4444444444444444444444444444444444444444" {
		t.Fatalf("gitea push did not update cache: %+v", st)
	}
}
