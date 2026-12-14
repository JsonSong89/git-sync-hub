package agent

import (
	"context"
	"strings"
	"time"
)

type watchCallbacks struct {
	isSuppressed func() bool
	onScheduled  func(nextAt time.Time)
	onFire       func()
}

// isIgnoredWatchPath returns true for paths inside any .git directory so
// Git's internal metadata writes never self-trigger auto-push.
func isIgnoredWatchPath(rel string) bool {
	if rel == "" {
		return false
	}
	norm := strings.ReplaceAll(rel, `\`, "/")
	norm = strings.TrimPrefix(norm, "./")
	for _, seg := range strings.Split(norm, "/") {
		if strings.EqualFold(seg, ".git") {
			return true
		}
	}
	return false
}

// runDebouncedLoop collapses bursts of dirty notifications into a single
// callback once the repository stays quiet for delay.
func runDebouncedLoop(ctx context.Context, delay time.Duration, dirtyCh <-chan struct{}, cb watchCallbacks) {
	if delay < time.Duration(MinAutoPushDelaySec)*time.Second {
		delay = time.Duration(MinAutoPushDelaySec) * time.Second
	}

	var (
		timer        *time.Timer
		timerC       <-chan time.Time
		lastNotifyUI time.Time
	)

	stopTimer := func() {
		if timer == nil {
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer = nil
		timerC = nil
	}

	defer func() {
		stopTimer()
		if cb.onScheduled != nil {
			cb.onScheduled(time.Time{})
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return

		case <-dirtyCh:
			if cb.isSuppressed != nil && cb.isSuppressed() {
				continue
			}
			now := time.Now()
			if timer == nil {
				timer = time.NewTimer(delay)
				timerC = timer.C
			} else {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(delay)
			}
			// Rate-limit UI next-push timestamp updates during rapid saves to avoid unnecessary redraws.
			if cb.onScheduled != nil && (lastNotifyUI.IsZero() || now.Sub(lastNotifyUI) >= 3*time.Second) {
				lastNotifyUI = now
				cb.onScheduled(now.Add(delay))
			}

		case <-timerC:
			timer = nil
			timerC = nil
			lastNotifyUI = time.Time{}
			if cb.onScheduled != nil {
				cb.onScheduled(time.Time{})
			}
			if cb.onFire != nil {
				cb.onFire()
			}
		}
	}
}
