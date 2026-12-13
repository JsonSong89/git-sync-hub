// Package applog writes structured application logs to a daily-rotated file
// (keeping 30 days) and maintains a bounded in-memory ring buffer with live
// subscriptions for the desktop log viewer. It also provides a slog.Handler
// bridge so packages using log/slog automatically feed the log view and file.
package applog

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Entry is one in-memory log message with a monotonic ID for list keying.
type Entry struct {
	ID    uint64
	Level string
	Text  string
}

const (
	// DirName is the fallback log directory when mygo.App.Path(PathLogs) is unavailable.
	DirName = ".log"
	// FileName is the active log file name.
	FileName = "git-sync-hub.log"
	// FilePrefix is the prefix for archived daily log files.
	FilePrefix = "git-sync-hub."
	// DefaultMaxLines is the ring buffer capacity for the live log page.
	DefaultMaxLines = 5000
	// RetentionDays is how many days of rotated daily logs are kept.
	RetentionDays = 30
)

var (
	mu          sync.Mutex
	file        *os.File
	logDir      string
	currentDate string
	maxLines    = DefaultMaxLines
	nextID      uint64
	entries     []Entry
	nextSubID   uint64
	subs        = map[uint64]func(){}
	now         = time.Now
)

const dateLayout = "2006-01-02"

// Init creates the log directory, rotates an older active log file if needed,
// prunes expired daily logs, and opens the active log file for appending.
func Init(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	mu.Lock()
	defer mu.Unlock()

	if file != nil {
		_ = file.Close()
		file = nil
	}

	today := now().Format(dateLayout)
	activePath := filepath.Join(dir, FileName)
	if info, err := os.Stat(activePath); err == nil {
		modDay := info.ModTime().Format(dateLayout)
		if modDay != today {
			rotateFileLocked(dir, modDay)
		}
	}
	pruneOldLogsLocked(dir, now())

	f, err := os.OpenFile(activePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	file = f
	logDir = dir
	currentDate = today
	return nil
}

// Close closes the active log file.
func Close() {
	mu.Lock()
	defer mu.Unlock()
	if file != nil {
		_ = file.Close()
		file = nil
	}
}

// Dir returns the initialized log directory, or empty if Init has not succeeded.
func Dir() string {
	mu.Lock()
	defer mu.Unlock()
	return logDir
}

// Text returns all buffered log messages separated by newlines.
func Text() string {
	mu.Lock()
	defer mu.Unlock()
	if len(entries) == 0 {
		return ""
	}
	var b strings.Builder
	for _, e := range entries {
		b.WriteString(e.Text)
		b.WriteByte('\n')
	}
	return b.String()
}

// Entries returns a copy of the ring buffer entries for UI rendering.
func Entries() []Entry {
	mu.Lock()
	defer mu.Unlock()
	out := make([]Entry, len(entries))
	copy(out, entries)
	return out
}

// Subscribe registers fn to be called whenever a new log entry is written.
func Subscribe(fn func()) func() {
	mu.Lock()
	nextSubID++
	id := nextSubID
	subs[id] = fn
	mu.Unlock()
	return func() {
		mu.Lock()
		delete(subs, id)
		mu.Unlock()
	}
}

// Clear empties the in-memory ring buffer without touching log files on disk.
func Clear() {
	mu.Lock()
	entries = nil
	listeners := copySubsLocked()
	mu.Unlock()
	for _, fn := range listeners {
		fn()
	}
}

// SetMaxLines sets the in-memory ring buffer limit (must be > 0).
func SetMaxLines(n int) {
	if n <= 0 {
		return
	}
	mu.Lock()
	maxLines = n
	if len(entries) > maxLines {
		entries = append([]Entry(nil), entries[len(entries)-maxLines:]...)
	}
	mu.Unlock()
}

// Logger is one package's lightweight formatted logger.
type Logger struct{ name string }

// New returns a named logger.
func New(name string) *Logger { return &Logger{name: name} }

func (l *Logger) Info(format string, args ...any)  { l.write("INFO", format, args...) }
func (l *Logger) Warn(format string, args ...any)  { l.write("WARN", format, args...) }
func (l *Logger) Error(format string, args ...any) { l.write("ERROR", format, args...) }

func (l *Logger) write(level, format string, args ...any) {
	msg := format
	if len(args) > 0 {
		msg = fmt.Sprintf(format, args...)
	}
	appendEntry(level, l.shortName(), msg)
}

func appendEntry(level, source, msg string) {
	ts := now()
	timeStr := ts.Format("2006-01-02 15:04:05.000")
	display := fmt.Sprintf("%s [%-5s] %s - %s", ts.Format("15:04:05"), level, source, msg)
	line := fmt.Sprintf("%s %-5s %s - %s\n", timeStr, level, source, msg)

	mu.Lock()
	nextID++
	entries = append(entries, Entry{ID: nextID, Level: level, Text: display})
	if len(entries) > maxLines {
		excess := len(entries) - maxLines
		copy(entries, entries[excess:])
		entries = entries[:maxLines]
	}

	if file != nil {
		today := ts.Format(dateLayout)
		if today != currentDate && logDir != "" {
			_ = file.Close()
			file = nil
			rotateFileLocked(logDir, currentDate)
			pruneOldLogsLocked(logDir, ts)
			if f, err := os.OpenFile(filepath.Join(logDir, FileName), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
				file = f
				currentDate = today
			}
		}
		if file != nil {
			_, _ = file.WriteString(line)
		}
	}
	listeners := copySubsLocked()
	mu.Unlock()

	for _, fn := range listeners {
		fn()
	}
}

// NewSlogLogger returns a *slog.Logger that forwards records into applog's
// ring buffer and rotated file at the requested minimum level.
func NewSlogLogger(source string, level slog.Level) *slog.Logger {
	return slog.New(&slogHandler{
		source: source,
		level:  level,
	})
}

// ParseSlogLevel converts a config log_level string into slog.Level.
func ParseSlogLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

type slogHandler struct {
	source string
	level  slog.Level
	attrs  []slog.Attr
	group  string
}

func (h *slogHandler) Enabled(_ context.Context, lvl slog.Level) bool {
	return lvl >= h.level
}

func (h *slogHandler) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	b.WriteString(r.Message)
	writeAttr := func(a slog.Attr) {
		if a.Equal(slog.Attr{}) {
			return
		}
		k := a.Key
		if h.group != "" {
			k = h.group + "." + k
		}
		b.WriteByte(' ')
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(a.Value.String())
	}
	for _, a := range h.attrs {
		writeAttr(a)
	}
	r.Attrs(func(a slog.Attr) bool {
		writeAttr(a)
		return true
	})

	lvl := strings.ToUpper(r.Level.String())
	src := h.source
	if src == "" {
		src = "agent"
	}
	appendEntry(lvl, src, b.String())
	return nil
}

func (h *slogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cp := *h
	cp.attrs = append(append([]slog.Attr(nil), h.attrs...), attrs...)
	return &cp
}

func (h *slogHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	cp := *h
	if cp.group == "" {
		cp.group = name
	} else {
		cp.group += "." + name
	}
	return &cp
}

func copySubsLocked() []func() {
	if len(subs) == 0 {
		return nil
	}
	out := make([]func(), 0, len(subs))
	for _, fn := range subs {
		out = append(out, fn)
	}
	return out
}

func rotateFileLocked(dir, day string) {
	if day == "" {
		return
	}
	src := filepath.Join(dir, FileName)
	dst := filepath.Join(dir, fmt.Sprintf("%s%s.log", FilePrefix, day))
	if _, err := os.Stat(dst); err == nil {
		if data, err := os.ReadFile(src); err == nil {
			if af, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
				_, _ = af.Write(data)
				_ = af.Close()
				_ = os.Remove(src)
			}
		}
		return
	}
	_ = os.Rename(src, dst)
}

func pruneOldLogsLocked(dir string, ref time.Time) {
	list, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Date(ref.Year(), ref.Month(), ref.Day(), 0, 0, 0, 0, ref.Location()).
		AddDate(0, 0, -RetentionDays)
	for _, entry := range list {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, FilePrefix) || !strings.HasSuffix(name, ".log") || name == FileName {
			continue
		}
		dayStr := strings.TrimSuffix(strings.TrimPrefix(name, FilePrefix), ".log")
		day, err := time.ParseInLocation(dateLayout, dayStr, ref.Location())
		if err != nil {
			continue
		}
		if day.Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

func (l *Logger) shortName() string {
	if len(l.name) <= 36 {
		return l.name
	}
	return l.name[len(l.name)-36:]
}
