package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	// MergeModeFFOnly only allows fast-forward merges (default, safest).
	MergeModeFFOnly = "ff-only"
	// MergeModeAutoMerge attempts a clean 3-way merge when diverged and immediately aborts on conflict.
	MergeModeAutoMerge = "auto-merge"

	// DefaultAutoPushDelaySec is the default quiet delay (seconds) after edits before auto commit & push.
	DefaultAutoPushDelaySec = 60
	// MinAutoPushDelaySec is the minimum auto-push delay to avoid excessive Git/disk IO.
	MinAutoPushDelaySec = 5
)

// Config holds the agent configuration per SPEC v1.0 §6.2, plus optional
// desktop client preferences (auto_connect, minimize_to_tray).
type Config struct {
	ClientID        string       `yaml:"client_id"`
	ServerURL       string       `yaml:"server_url"`
	WSToken         string       `yaml:"ws_token"`
	LogLevel        string       `yaml:"log_level"`
	FallbackPollSec int          `yaml:"fallback_poll_sec"`
	SyncOnReconnect bool         `yaml:"sync_on_reconnect"`
	AutoConnect     bool         `yaml:"auto_connect,omitempty"`
	MinimizeToTray  bool         `yaml:"minimize_to_tray,omitempty"`
	Repos           []RepoConfig `yaml:"repos"`
}

// RepoConfig describes one local Git repository managed by the agent.
type RepoConfig struct {
	Name             string `yaml:"name,omitempty"`
	Path             string `yaml:"path"`
	Branch           string `yaml:"branch"`
	Remote           string `yaml:"remote,omitempty"`
	MergeMode        string `yaml:"merge_mode,omitempty"`
	GitTimeoutSec    int    `yaml:"git_timeout_sec,omitempty"`
	PostSyncCmd      string `yaml:"post_sync_cmd,omitempty"`
	Paused           bool   `yaml:"paused,omitempty"`
	AutoPush         bool   `yaml:"auto_push,omitempty"`
	AutoPushDelaySec int    `yaml:"auto_push_delay_sec,omitempty"`
	CommitMessage    string `yaml:"commit_message,omitempty"`
}

// DefaultConfig returns a Config initialized with safe SPEC defaults.
func DefaultConfig() Config {
	host, _ := os.Hostname()
	if host == "" {
		host = "git-sync-agent"
	}
	return Config{
		ClientID:        host,
		ServerURL:       "wss://sync.example.com/ws",
		LogLevel:        "info",
		FallbackPollSec: 600,
		SyncOnReconnect: true,
		AutoConnect:     true,
		MinimizeToTray:  true,
		Repos:           []RepoConfig{},
	}
}

// LoadConfig reads an agent YAML configuration file from path.
func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("read agent config: %w", err)
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parse agent config: %w", err)
	}
	cfg.ApplyDefaults()
	return cfg, nil
}

// LoadOrDefault loads config from path, returning DefaultConfig if the file does not exist.
func LoadOrDefault(path string) (Config, bool, error) {
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			cfg := DefaultConfig()
			cfg.ApplyDefaults()
			return cfg, false, nil
		}
		return DefaultConfig(), false, err
	}
	cfg, err := LoadConfig(path)
	return cfg, true, err
}

// SaveConfig writes cfg as YAML to path, creating parent directories if needed.
func SaveConfig(path string, cfg Config) error {
	cfg.ApplyDefaults()
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("mkdir config dir: %w", err)
		}
	}
	data, err := yaml.Marshal(&cfg)
	if err != nil {
		return fmt.Errorf("marshal agent config: %w", err)
	}
	return os.WriteFile(path, data, 0o600)
}

// ApplyDefaults normalizes missing fields on cfg and each repo entry.
func (c *Config) ApplyDefaults() {
	c.ClientID = strings.TrimSpace(c.ClientID)
	if c.ClientID == "" {
		if host, err := os.Hostname(); err == nil && host != "" {
			c.ClientID = host
		} else {
			c.ClientID = "git-sync-agent"
		}
	}
	c.ServerURL = strings.TrimSpace(c.ServerURL)
	c.WSToken = strings.TrimSpace(c.WSToken)
	if strings.TrimSpace(c.LogLevel) == "" {
		c.LogLevel = "info"
	}
	if c.FallbackPollSec < 0 {
		c.FallbackPollSec = 0
	}
	for i := range c.Repos {
		c.Repos[i].ApplyDefaults()
	}
}

// ApplyDefaults fills missing defaults for a single repository configuration.
func (r *RepoConfig) ApplyDefaults() {
	r.Name = strings.TrimSpace(r.Name)
	r.Path = strings.TrimSpace(r.Path)
	r.Branch = strings.TrimPrefix(strings.TrimSpace(r.Branch), "refs/heads/")
	if r.Branch == "" {
		r.Branch = "main"
	}
	r.Remote = strings.TrimSpace(r.Remote)
	if r.Remote == "" {
		r.Remote = "origin"
	}
	r.MergeMode = strings.ToLower(strings.TrimSpace(r.MergeMode))
	if r.MergeMode != MergeModeAutoMerge {
		r.MergeMode = MergeModeFFOnly
	}
	if r.GitTimeoutSec <= 0 {
		r.GitTimeoutSec = 60
	}
	r.PostSyncCmd = strings.TrimSpace(r.PostSyncCmd)
	if r.AutoPush && r.AutoPushDelaySec <= 0 {
		r.AutoPushDelaySec = DefaultAutoPushDelaySec
	}
	if r.AutoPushDelaySec > 0 && r.AutoPushDelaySec < MinAutoPushDelaySec {
		r.AutoPushDelaySec = MinAutoPushDelaySec
	}
	r.CommitMessage = strings.TrimSpace(r.CommitMessage)
}

// EffectiveAutoPushDelay returns the configured debounce delay duration (clamped to safe bounds).
func (r RepoConfig) EffectiveAutoPushDelay() time.Duration {
	sec := r.AutoPushDelaySec
	if sec <= 0 {
		sec = DefaultAutoPushDelaySec
	}
	if sec < MinAutoPushDelaySec {
		sec = MinAutoPushDelaySec
	}
	return time.Duration(sec) * time.Second
}

// DisplayName returns the configured Name or falls back to the folder basename.
func (r RepoConfig) DisplayName() string {
	if r.Name != "" {
		return r.Name
	}
	if r.Path != "" {
		return filepath.Base(filepath.Clean(r.Path))
	}
	return "(未命名仓库)"
}

// Clone returns a deep copy of Config.
func (c Config) Clone() Config {
	cp := c
	cp.Repos = make([]RepoConfig, len(c.Repos))
	copy(cp.Repos, c.Repos)
	return cp
}
