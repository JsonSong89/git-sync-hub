//go:build !windows

package agent

import (
	"context"
	"log/slog"
	"time"
)

// watchRepoChanges provides a lightweight zero-dependency periodic check on
// non-Windows platforms. AutoCommitAndPush exits immediately without network IO
// when git status --porcelain is clean.
func watchRepoChanges(ctx context.Context, path string, delay time.Duration, logger *slog.Logger, cb watchCallbacks) {
	if logger == nil {
		logger = slog.Default()
	}
	if delay < time.Duration(MinAutoPushDelaySec)*time.Second {
		delay = time.Duration(MinAutoPushDelaySec) * time.Second
	}

	logger.Info("auto-push timer started", "path", path, "interval", delay.String())
	defer logger.Info("auto-push timer stopped", "path", path)

	ticker := time.NewTicker(delay)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if cb.isSuppressed != nil && cb.isSuppressed() {
				continue
			}
			if cb.onFire != nil {
				cb.onFire()
			}
		}
	}
}
