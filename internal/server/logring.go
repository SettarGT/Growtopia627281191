package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
)

// LogRing is a slog handler that mirrors every log line into stdout (JSON)
// and into an in-memory ring buffer which /status.json serves to the
// browser status page — so the customer can watch the server terminal
// live without SSH access.
type LogRing struct {
	buf  *ringBuf
	next slog.Handler
}

type ringBuf struct {
	mu    sync.Mutex
	lines []string
	max   int
}

// NewLogRing wraps the given base handler (usually a JSON stdout handler).
// A nil base discards stdout output (used in tests).
func NewLogRing(base slog.Handler, maxLines int) *LogRing {
	if maxLines <= 0 {
		maxLines = 300
	}
	if base == nil {
		base = slog.NewTextHandler(io.Discard, nil)
	}
	return &LogRing{buf: &ringBuf{lines: make([]string, 0, maxLines), max: maxLines}, next: base}
}

// Enabled implements slog.Handler.
func (r *LogRing) Enabled(ctx context.Context, l slog.Level) bool {
	return r.next.Enabled(ctx, l)
}

// WithAttrs implements slog.Handler.
func (r *LogRing) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &LogRing{buf: r.buf, next: r.next.WithAttrs(attrs)}
}

// WithGroup implements slog.Handler.
func (r *LogRing) WithGroup(name string) slog.Handler {
	return &LogRing{buf: r.buf, next: r.next.WithGroup(name)}
}

// Handle formats a compact line for the ring and delegates to the base.
func (r *LogRing) Handle(ctx context.Context, rec slog.Record) error {
	err := r.next.Handle(ctx, rec)
	line := fmt.Sprintf("%s %-5s %s",
		rec.Time.Format("15:04:05"),
		levelShort(rec.Level),
		rec.Message)
	attrs := make([]string, 0, rec.NumAttrs())
	rec.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, fmt.Sprintf("%s=%v", a.Key, a.Value.Any()))
		return true
	})
	if len(attrs) > 0 {
		line += "  " + strings.Join(attrs, " ")
	}
	r.buf.mu.Lock()
	r.buf.lines = append(r.buf.lines, line)
	if len(r.buf.lines) > r.buf.max {
		r.buf.lines = r.buf.lines[len(r.buf.lines)-r.buf.max:]
	}
	r.buf.mu.Unlock()
	return err
}

// Lines returns the most recent n lines (or all of them when n <= 0).
func (r *LogRing) Lines(n int) []string {
	r.buf.mu.Lock()
	defer r.buf.mu.Unlock()
	if n <= 0 || n > len(r.buf.lines) {
		n = len(r.buf.lines)
	}
	out := make([]string, n)
	copy(out, r.buf.lines[len(r.buf.lines)-n:])
	return out
}

func levelShort(l slog.Level) string {
	switch {
	case l >= slog.LevelError:
		return "ERROR"
	case l >= slog.LevelWarn:
		return "WARN"
	case l >= slog.LevelInfo:
		return "INFO"
	default:
		return "DEBUG"
	}
}
