package applog

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRingBufferAndSlogBridge(t *testing.T) {
	Clear()
	SetMaxLines(3)
	dir := t.TempDir()
	t.Cleanup(func() {
		Close()
		SetMaxLines(DefaultMaxLines)
		Clear()
	})

	if err := Init(dir); err != nil {
		t.Fatalf("Init: %v", err)
	}

	notified := 0
	unsub := Subscribe(func() { notified++ })
	defer unsub()

	New("app").Info("hello %s", "world")
	sl := NewSlogLogger("agent", slog.LevelInfo)
	sl.Info("synced repo", "branch", "main")
	sl.Warn("conflict aborted", "repo", "demo")
	sl.Error("fetch failed", "err", "timeout")

	entries := Entries()
	if len(entries) != 3 {
		t.Fatalf("len(entries) = %d, want 3", len(entries))
	}
	if !strings.Contains(entries[0].Text, "synced repo branch=main") {
		t.Errorf("unexpected entry[0]: %q", entries[0].Text)
	}
	if !strings.Contains(entries[2].Text, "fetch failed err=timeout") {
		t.Errorf("unexpected entry[2]: %q", entries[2].Text)
	}
	if notified != 4 {
		t.Errorf("notified = %d, want 4", notified)
	}

	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	if !strings.Contains(string(raw), "hello world") || !strings.Contains(string(raw), "fetch failed err=timeout") {
		t.Errorf("log file missing expected lines:\n%s", string(raw))
	}
}
