package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"git-sync-hub/pkg/giturl"
)

const (
	zeroSHA            = "0000000000000000000000000000000000000000"
	maxWebhookBodySize = 5 << 20 // 5 MiB
)

type parsedPush struct {
	Ref        string
	After      string
	Deleted    bool
	RepoURL    string
	CommitTime int64
}

func (s *Server) handleGitHubWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	secret := s.cfg.Webhooks.GitHubSecret
	if secret == "" {
		http.Error(w, "github webhook not configured", http.StatusForbidden)
		return
	}

	body, err := readLimitedBody(r)
	if err != nil {
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}

	sig := r.Header.Get("X-Hub-Signature-256")
	if !verifyHMACSHA256(body, secret, sig, true) {
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}

	if ev := r.Header.Get("X-GitHub-Event"); ev == "ping" {
		writeJSON(w, http.StatusOK, map[string]any{"status": "pong"})
		return
	} else if ev != "" && ev != "push" {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ignored", "reason": "event=" + ev})
		return
	}

	var payload struct {
		Ref        string `json:"ref"`
		After      string `json:"after"`
		Deleted    bool   `json:"deleted"`
		HeadCommit *struct {
			ID        string `json:"id"`
			Timestamp string `json:"timestamp"`
		} `json:"head_commit"`
		Commits []struct {
			ID        string `json:"id"`
			Timestamp string `json:"timestamp"`
		} `json:"commits"`
		Repository struct {
			CloneURL string `json:"clone_url"`
			HTMLURL  string `json:"html_url"`
			SSHURL   string `json:"ssh_url"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "invalid json payload", http.StatusBadRequest)
		return
	}

	tsStr := ""
	if payload.HeadCommit != nil {
		tsStr = payload.HeadCommit.Timestamp
	}
	if tsStr == "" && len(payload.Commits) > 0 {
		tsStr = payload.Commits[len(payload.Commits)-1].Timestamp
	}

	s.dispatchPush(w, parsedPush{
		Ref:        payload.Ref,
		After:      payload.After,
		Deleted:    payload.Deleted,
		RepoURL:    firstNonEmpty(payload.Repository.CloneURL, payload.Repository.HTMLURL, payload.Repository.SSHURL),
		CommitTime: s.parseCommitTime(tsStr),
	})
}

func (s *Server) handleGitLabWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	expected := s.cfg.Webhooks.GitLabToken
	if expected == "" {
		http.Error(w, "gitlab webhook not configured", http.StatusForbidden)
		return
	}

	got := r.Header.Get("X-Gitlab-Token")
	if !secureStringEqual(got, expected) {
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}

	body, err := readLimitedBody(r)
	if err != nil {
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}

	var payload struct {
		ObjectKind string `json:"object_kind"`
		Ref        string `json:"ref"`
		After      string `json:"after"`
		Project    struct {
			GitHTTPURL string `json:"git_http_url"`
			HTTPURL    string `json:"http_url"`
			WebURL     string `json:"web_url"`
			GitSSHURL  string `json:"git_ssh_url"`
		} `json:"project"`
		Commits []struct {
			ID        string `json:"id"`
			Timestamp string `json:"timestamp"`
		} `json:"commits"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "invalid json payload", http.StatusBadRequest)
		return
	}
	if payload.ObjectKind != "" && payload.ObjectKind != "push" {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ignored", "reason": "object_kind=" + payload.ObjectKind})
		return
	}

	tsStr := ""
	for i := len(payload.Commits) - 1; i >= 0; i-- {
		if payload.Commits[i].ID == payload.After && payload.Commits[i].Timestamp != "" {
			tsStr = payload.Commits[i].Timestamp
			break
		}
	}
	if tsStr == "" && len(payload.Commits) > 0 {
		tsStr = payload.Commits[len(payload.Commits)-1].Timestamp
	}

	s.dispatchPush(w, parsedPush{
		Ref:        payload.Ref,
		After:      payload.After,
		RepoURL:    firstNonEmpty(payload.Project.GitHTTPURL, payload.Project.HTTPURL, payload.Project.WebURL, payload.Project.GitSSHURL),
		CommitTime: s.parseCommitTime(tsStr),
	})
}

func (s *Server) handleGiteaWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	secret := s.cfg.Webhooks.GiteaSecret
	if secret == "" {
		http.Error(w, "gitea webhook not configured", http.StatusForbidden)
		return
	}

	body, err := readLimitedBody(r)
	if err != nil {
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}

	sig := r.Header.Get("X-Gitea-Signature")
	if !verifyHMACSHA256(body, secret, sig, false) {
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}

	if ev := r.Header.Get("X-Gitea-Event"); ev != "" && ev != "push" {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ignored", "reason": "event=" + ev})
		return
	}

	var payload struct {
		Ref        string `json:"ref"`
		After      string `json:"after"`
		HeadCommit *struct {
			ID        string `json:"id"`
			Timestamp string `json:"timestamp"`
		} `json:"head_commit"`
		Commits []struct {
			ID        string `json:"id"`
			Timestamp string `json:"timestamp"`
		} `json:"commits"`
		Repository struct {
			CloneURL string `json:"clone_url"`
			HTMLURL  string `json:"html_url"`
			SSHURL   string `json:"ssh_url"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "invalid json payload", http.StatusBadRequest)
		return
	}

	tsStr := ""
	if payload.HeadCommit != nil {
		tsStr = payload.HeadCommit.Timestamp
	}
	if tsStr == "" && len(payload.Commits) > 0 {
		tsStr = payload.Commits[len(payload.Commits)-1].Timestamp
	}

	s.dispatchPush(w, parsedPush{
		Ref:        payload.Ref,
		After:      payload.After,
		RepoURL:    firstNonEmpty(payload.Repository.CloneURL, payload.Repository.HTMLURL, payload.Repository.SSHURL),
		CommitTime: s.parseCommitTime(tsStr),
	})
}

// handleCodeupWebhook implements the Aliyun Codeup (云效代码管理) push hook.
// Codeup sends the shared secret in the X-Codeup-Token header (plain compare,
// not HMAC) and puts the repository URLs under "repository" instead of the
// GitLab-style "project" object, so it cannot share /webhook/gitlab.
func (s *Server) handleCodeupWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	expected := s.cfg.Webhooks.CodeupToken
	if expected == "" {
		http.Error(w, "codeup webhook not configured", http.StatusForbidden)
		return
	}

	if !secureStringEqual(r.Header.Get("X-Codeup-Token"), expected) {
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}

	body, err := readLimitedBody(r)
	if err != nil {
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}

	var payload struct {
		ObjectKind string `json:"object_kind"`
		Ref        string `json:"ref"`
		After      string `json:"after"`
		Deleted    bool   `json:"deleted"`
		Repository struct {
			GitHTTPURL string `json:"git_http_url"`
			GitSSHURL  string `json:"git_ssh_url"`
			URL        string `json:"url"`
			Homepage   string `json:"homepage"`
		} `json:"repository"`
		Project struct {
			GitHTTPURL string `json:"git_http_url"`
			HTTPURL    string `json:"http_url"`
			WebURL     string `json:"web_url"`
			GitSSHURL  string `json:"git_ssh_url"`
		} `json:"project"`
		Commits []struct {
			ID        string `json:"id"`
			Timestamp string `json:"timestamp"`
		} `json:"commits"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "invalid json payload", http.StatusBadRequest)
		return
	}
	if payload.ObjectKind != "" && payload.ObjectKind != "push" {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ignored", "reason": "object_kind=" + payload.ObjectKind})
		return
	}

	tsStr := ""
	for i := len(payload.Commits) - 1; i >= 0; i-- {
		if payload.Commits[i].ID == payload.After && payload.Commits[i].Timestamp != "" {
			tsStr = payload.Commits[i].Timestamp
			break
		}
	}
	if tsStr == "" && len(payload.Commits) > 0 {
		tsStr = payload.Commits[len(payload.Commits)-1].Timestamp
	}

	s.dispatchPush(w, parsedPush{
		Ref:     payload.Ref,
		After:   payload.After,
		Deleted: payload.Deleted,
		RepoURL: firstNonEmpty(
			payload.Repository.GitHTTPURL,
			payload.Repository.URL,
			payload.Repository.GitSSHURL,
			payload.Repository.Homepage,
			payload.Project.GitHTTPURL,
			payload.Project.HTTPURL,
			payload.Project.WebURL,
			payload.Project.GitSSHURL,
		),
		CommitTime: s.parseCommitTime(tsStr),
	})
}

func (s *Server) dispatchPush(w http.ResponseWriter, p parsedPush) {
	if !strings.HasPrefix(p.Ref, "refs/heads/") {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ignored", "reason": "non-branch ref"})
		return
	}
	if p.Deleted || p.After == "" || p.After == zeroSHA {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ignored", "reason": "branch deleted"})
		return
	}
	if p.RepoURL == "" {
		http.Error(w, "missing repository url", http.StatusBadRequest)
		return
	}

	repoKey := giturl.RepoKey(p.RepoURL, p.Ref)
	notified := s.hub.HandleWebhook(repoKey, p.After, p.CommitTime)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"repo_key": repoKey,
		"notified": notified,
	})
}

func (s *Server) parseCommitTime(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw != "" {
		for _, layout := range []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02T15:04:05-0700",
			"2006-01-02 15:04:05 -0700",
		} {
			if t, err := time.Parse(layout, raw); err == nil {
				return t.Unix()
			}
		}
	}
	return s.now().Unix()
}

func verifyHMACSHA256(body []byte, secret, sigHeader string, requirePrefix bool) bool {
	sigHeader = strings.TrimSpace(sigHeader)
	if sigHeader == "" {
		return false
	}
	if strings.HasPrefix(sigHeader, "sha256=") {
		sigHeader = strings.TrimPrefix(sigHeader, "sha256=")
	} else if requirePrefix {
		return false
	}

	gotMAC, err := hex.DecodeString(sigHeader)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	expectedMAC := mac.Sum(nil)
	return hmac.Equal(gotMAC, expectedMAC)
}

func secureStringEqual(a, b string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func readLimitedBody(r *http.Request) ([]byte, error) {
	defer r.Body.Close()
	return io.ReadAll(io.LimitReader(r.Body, maxWebhookBodySize))
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
