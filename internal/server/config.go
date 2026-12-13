package server

import (
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

// Config holds the relay server configuration per SPEC v1.0 §6.1.
type Config struct {
	ListenAddr string          `yaml:"listen_addr"`
	LogLevel   string          `yaml:"log_level"`
	Auth       AuthConfig      `yaml:"auth"`
	Webhooks   WebhooksConfig  `yaml:"webhooks"`
	Heartbeat  HeartbeatConfig `yaml:"heartbeat"`
}

// AuthConfig configures WebSocket client authentication.
type AuthConfig struct {
	WSToken string `yaml:"ws_token"`
}

// WebhooksConfig holds per-platform webhook verification secrets.
type WebhooksConfig struct {
	GitHubSecret string `yaml:"github_secret"`
	GitLabToken  string `yaml:"gitlab_token"`
	GiteaSecret  string `yaml:"gitea_secret"`
	CodeupToken  string `yaml:"codeup_token"`
}

// HeartbeatConfig configures server WebSocket ping/pong timeouts.
type HeartbeatConfig struct {
	PingIntervalSec int `yaml:"ping_interval_sec"`
	PongTimeoutSec  int `yaml:"pong_timeout_sec"`
}

// DefaultConfig returns a Config populated with SPEC defaults.
func DefaultConfig() Config {
	return Config{
		ListenAddr: "127.0.0.1:8080",
		LogLevel:   "info",
		Heartbeat: HeartbeatConfig{
			PingIntervalSec: 30,
			PongTimeoutSec:  90,
		},
	}
}

// LoadConfig reads and validates a server YAML configuration file.
func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("read server config: %w", err)
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parse server config: %w", err)
	}
	cfg.ApplyDefaults()
	return cfg, nil
}

// ApplyDefaults fills missing zero-value fields with SPEC defaults.
func (c *Config) ApplyDefaults() {
	if c.ListenAddr == "" {
		c.ListenAddr = "127.0.0.1:8080"
	}
	if c.LogLevel == "" {
		c.LogLevel = "info"
	}
	if c.Heartbeat.PingIntervalSec <= 0 {
		c.Heartbeat.PingIntervalSec = 30
	}
	if c.Heartbeat.PongTimeoutSec <= 0 {
		c.Heartbeat.PongTimeoutSec = 90
	}
	if c.Heartbeat.PongTimeoutSec <= c.Heartbeat.PingIntervalSec {
		c.Heartbeat.PongTimeoutSec = c.Heartbeat.PingIntervalSec * 3
	}
}

// PingInterval returns the configured ping period.
func (c Config) PingInterval() time.Duration {
	if c.Heartbeat.PingIntervalSec <= 0 {
		return 30 * time.Second
	}
	return time.Duration(c.Heartbeat.PingIntervalSec) * time.Second
}

// PongTimeout returns the configured WebSocket read deadline duration.
func (c Config) PongTimeout() time.Duration {
	if c.Heartbeat.PongTimeoutSec <= 0 {
		return 90 * time.Second
	}
	return time.Duration(c.Heartbeat.PongTimeoutSec) * time.Second
}
