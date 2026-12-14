package agent

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git-sync-hub/internal/server"
	"git-sync-hub/pkg/giturl"
	"git-sync-hub/pkg/protocol"
)

func TestEndToEndServerWebhookToAgentGitSync(t *testing.T) {
	env := setupGitTestEnv(t)

	// Configure a second remote URL alias or reuse bareDir normalized URL.
	// Set an extra push-matching URL via a local remote URL so GitHub webhook URL matches agent's origin.
	// Wait: bareDir is a local filesystem path, so giturl.Normalize(bareDir) works identically on both sides!
	originURL := runGitCmd(t, env.agentDir, "remote", "get-url", "origin")

	srvCfg := server.DefaultConfig()
	srvCfg.Auth.WSToken = "e2e-token"
	srvCfg.Webhooks.GitHubSecret = "e2e-gh-secret"
	srvCfg.Heartbeat.PingIntervalSec = 5
	srvCfg.Heartbeat.PongTimeoutSec = 15

	relay := server.New(srvCfg, testLogger())
	ts := httptest.NewServer(relay)
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	agentCfg := DefaultConfig()
	agentCfg.ClientID = "e2e-agent"
	agentCfg.ServerURL = wsURL
	agentCfg.WSToken = srvCfg.Auth.WSToken
	agentCfg.FallbackPollSec = 0
	agentCfg.Repos = []RepoConfig{
		{
			Path:      env.agentDir,
			Branch:    "main",
			MergeMode: MergeModeFFOnly,
		},
	}

	svc := NewService(agentCfg, "", testLogger())
	svc.Start()
	defer svc.Stop()

	// Wait for agent to connect and register.
	waitUntil(t, 5*time.Second, "agent connected", func() bool {
		snap := svc.Snapshot()
		clients, rooms, _ := relay.Hub().Stats()
		return snap.Conn.State == ConnConnected && clients == 1 && rooms == 1
	})

	// Push a new commit to bare origin from pusher.
	writeText(t, filepath.Join(env.pusherDir, "hello.txt"), "webhook-driven sync!\n")
	runGitCmd(t, env.pusherDir, "add", ".")
	runGitCmd(t, env.pusherDir, "commit", "-m", "push for webhook")
	runGitCmd(t, env.pusherDir, "push", "origin", "main")
	newHash := runGitCmd(t, env.pusherDir, "rev-parse", "HEAD")

	// Send signed GitHub Push Webhook to relay server.
	escapedURL := strings.ReplaceAll(originURL, `\`, `\\`)
	body := []byte(fmt.Sprintf(
		`{"ref":"refs/heads/main","after":"%s","head_commit":{"timestamp":"2026-05-01T12:00:00Z"},"repository":{"clone_url":"%s"}}`,
		newHash, escapedURL,
	))
	mac := hmac.New(sha256.New, []byte(srvCfg.Webhooks.GitHubSecret))
	_, _ = mac.Write(body)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	req, err := http.NewRequest(http.MethodPost, ts.URL+"/webhook/github", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-Hub-Signature-256", sig)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("webhook request failed: resp=%v err=%v", resp, err)
	}
	resp.Body.Close()

	// Wait until agent pulls and reports synced with newHash.
	waitUntil(t, 5*time.Second, "agent synced new commit", func() bool {
		snap := svc.Snapshot()
		if len(snap.Repos) != 1 {
			return false
		}
		r := snap.Repos[0]
		return r.Status == protocol.StatusSynced && r.Hash == newHash && !r.Syncing
	})

	if got := runGitCmd(t, env.agentDir, "rev-parse", "HEAD"); got != newHash {
		t.Fatalf("agent repo HEAD = %s, want %s", got, newHash)
	}

	// Verify RepoKey matched expected key.
	wantKey := giturl.RepoKey(originURL, "main")
	if got := svc.Snapshot().Repos[0].RepoKey; got != wantKey {
		t.Fatalf("repo key = %s, want %s", got, wantKey)
	}
}

func TestIsIgnoredWatchPath(t *testing.T) {
	cases := []struct {
		rel  string
		want bool
	}{
		{".git", true},
		{`.git\index.lock`, true},
		{`.GIT\objects\ab\cd`, true},
		{"sub/.git/HEAD", true},
		{".gitignore", false},
		{`bruno\auth\login.bru`, false},
		{"README.md", false},
	}
	for _, tc := range cases {
		if got := isIgnoredWatchPath(tc.rel); got != tc.want {
			t.Errorf("isIgnoredWatchPath(%q) = %v, want %v", tc.rel, got, tc.want)
		}
	}
}

func TestPauseControlsAndManualPush(t *testing.T) {
	env := setupGitTestEnv(t)
	agentCfg := DefaultConfig()
	agentCfg.ServerURL = ""
	agentCfg.FallbackPollSec = 0
	agentCfg.Repos = []RepoConfig{
		{
			Path:             env.agentDir,
			Branch:           "main",
			AutoPush:         true,
			AutoPushDelaySec: 30,
		},
	}

	svc := NewService(agentCfg, "", testLogger())
	svc.StartAutoPush()
	defer svc.Stop()

	// Toggle global pause.
	svc.SetPaused(true)
	if !svc.Snapshot().Paused {
		t.Fatalf("expected global paused = true")
	}
	svc.SetPaused(false)
	if svc.Snapshot().Paused {
		t.Fatalf("expected global paused = false")
	}

	// Toggle per-repo pause.
	if err := svc.SetRepoPaused(0, true); err != nil {
		t.Fatalf("SetRepoPaused(true): %v", err)
	}
	if !svc.Snapshot().Repos[0].Config.Paused {
		t.Fatalf("expected repo 0 paused = true")
	}
	if err := svc.SetRepoPaused(0, false); err != nil {
		t.Fatalf("SetRepoPaused(false): %v", err)
	}

	// Edit file and trigger manual push via Service.PushRepo.
	writeText(t, filepath.Join(env.agentDir, "collection.bru"), "v1\n")
	if !svc.PushRepo(0) {
		t.Fatalf("PushRepo(0) returned false")
	}
	waitUntil(t, 5*time.Second, "manual push completed", func() bool {
		snap := svc.Snapshot()
		return len(snap.Repos) == 1 && !snap.Repos[0].Syncing && !snap.Repos[0].LastPushAt.IsZero()
	})
	originHead := runGitCmd(t, env.bareDir, "rev-parse", "refs/heads/main")
	if got := svc.Snapshot().Repos[0].Hash; got != originHead {
		t.Fatalf("pushed hash = %s, want origin HEAD %s", got, originHead)
	}
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}
