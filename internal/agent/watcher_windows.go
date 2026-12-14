//go:build windows

package agent

import (
	"context"
	"errors"
	"log/slog"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const winWatchNotifyMask = windows.FILE_NOTIFY_CHANGE_FILE_NAME |
	windows.FILE_NOTIFY_CHANGE_DIR_NAME |
	windows.FILE_NOTIFY_CHANGE_LAST_WRITE |
	windows.FILE_NOTIFY_CHANGE_SIZE

// watchRepoChanges monitors path recursively using a single Windows directory
// handle (ReadDirectoryChangesW with bWatchSubtree=true). When idle, the
// goroutine sleeps inside WaitForMultipleObjects with zero CPU and zero disk IO.
func watchRepoChanges(ctx context.Context, path string, delay time.Duration, logger *slog.Logger, cb watchCallbacks) {
	if logger == nil {
		logger = slog.Default()
	}

	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		logger.Warn("auto-push watch invalid path", "path", path, "err", err)
		return
	}

	dirHandle, err := windows.CreateFile(
		pathPtr,
		windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED,
		0,
	)
	if err != nil {
		logger.Warn("auto-push open watch dir failed", "path", path, "err", err)
		return
	}
	defer windows.CloseHandle(dirHandle)

	ioEvent, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		logger.Warn("auto-push create io event failed", "path", path, "err", err)
		return
	}
	defer windows.CloseHandle(ioEvent)

	stopEvent, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		logger.Warn("auto-push create stop event failed", "path", path, "err", err)
		return
	}
	defer windows.CloseHandle(stopEvent)

	dirtyCh := make(chan struct{}, 1)
	markDirty := func() {
		select {
		case dirtyCh <- struct{}{}:
		default:
		}
	}

	debCtx, cancelDeb := context.WithCancel(ctx)
	debDone := make(chan struct{})
	go func() {
		defer close(debDone)
		runDebouncedLoop(debCtx, delay, dirtyCh, cb)
	}()
	defer func() {
		cancelDeb()
		<-debDone
	}()

	watchDone := make(chan struct{})
	stopBridgeDone := make(chan struct{})
	go func() {
		defer close(stopBridgeDone)
		select {
		case <-ctx.Done():
			_ = windows.SetEvent(stopEvent)
		case <-watchDone:
		}
	}()
	defer func() {
		close(watchDone)
		<-stopBridgeDone
	}()

	buf := make([]byte, 16*1024)
	handles := []windows.Handle{stopEvent, ioEvent}

	logger.Info("auto-push watcher started (windows)", "path", path, "delay", delay.String())
	defer logger.Info("auto-push watcher stopped", "path", path)

	for {
		if ctx.Err() != nil {
			return
		}
		_ = windows.ResetEvent(ioEvent)
		overlapped := windows.Overlapped{HEvent: ioEvent}

		err := windows.ReadDirectoryChanges(
			dirHandle,
			&buf[0],
			uint32(len(buf)),
			true, // watch entire subtree with 1 OS handle
			winWatchNotifyMask,
			nil,
			&overlapped,
			0,
		)
		if err != nil && !errors.Is(err, windows.ERROR_IO_PENDING) {
			if ctx.Err() != nil {
				return
			}
			logger.Warn("auto-push ReadDirectoryChanges failed", "path", path, "err", err)
			return
		}

		waitRes, waitErr := windows.WaitForMultipleObjects(handles, false, windows.INFINITE)
		runtime.KeepAlive(buf)
		runtime.KeepAlive(&overlapped)

		if waitErr != nil {
			_ = windows.CancelIoEx(dirHandle, &overlapped)
			var ignored uint32
			_ = windows.GetOverlappedResult(dirHandle, &overlapped, &ignored, true)
			runtime.KeepAlive(buf)
			runtime.KeepAlive(&overlapped)
			if ctx.Err() != nil {
				return
			}
			logger.Warn("auto-push WaitForMultipleObjects failed", "path", path, "err", waitErr)
			return
		}

		// stopEvent signaled.
		if waitRes == windows.WAIT_OBJECT_0 {
			_ = windows.CancelIoEx(dirHandle, &overlapped)
			var ignored uint32
			_ = windows.GetOverlappedResult(dirHandle, &overlapped, &ignored, true)
			runtime.KeepAlive(buf)
			runtime.KeepAlive(&overlapped)
			return
		}

		var bytesReturned uint32
		ovErr := windows.GetOverlappedResult(dirHandle, &overlapped, &bytesReturned, false)
		if ovErr != nil {
			if errors.Is(ovErr, windows.ERROR_OPERATION_ABORTED) || ctx.Err() != nil {
				return
			}
			if errors.Is(ovErr, windows.ERROR_NOTIFY_ENUM_DIR) {
				markDirty()
				continue
			}
			logger.Warn("auto-push GetOverlappedResult failed", "path", path, "err", ovErr)
			return
		}

		if bytesReturned == 0 {
			// Kernel buffer overflowed; trigger debounced check so no edits are missed.
			markDirty()
			continue
		}

		if hasRelevantNotifyEvent(buf[:bytesReturned]) {
			markDirty()
		}
	}
}

func hasRelevantNotifyEvent(raw []byte) bool {
	const headerSize = int(unsafe.Offsetof(windows.FileNotifyInformation{}.FileName))
	offset := 0
	for offset+headerSize <= len(raw) {
		info := (*windows.FileNotifyInformation)(unsafe.Pointer(&raw[offset]))
		nameBytes := int(info.FileNameLength)
		nameStart := offset + headerSize
		if nameBytes > 0 && nameStart+nameBytes <= len(raw) {
			u16 := unsafe.Slice(&info.FileName, nameBytes/2)
			rel := syscall.UTF16ToString(u16)
			if !isIgnoredWatchPath(rel) {
				return true
			}
		}
		if info.NextEntryOffset == 0 {
			break
		}
		next := offset + int(info.NextEntryOffset)
		if next <= offset || next > len(raw) {
			break
		}
		offset = next
	}
	return false
}
