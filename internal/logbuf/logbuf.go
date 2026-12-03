package logbuf

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// Entry represents a single structured log record retained in memory.
type Entry struct {
	Time  string            `json:"time"`
	Level string            `json:"level"`
	Msg   string            `json:"msg"`
	Attrs map[string]string `json:"attrs,omitempty"`
}

// Buffer is a thread-safe fixed-capacity ring buffer of recent slog entries.
type Buffer struct {
	mu      sync.RWMutex
	entries []Entry
	cap     int
	next    int
	count   int
}

// New creates a Buffer holding up to capacity recent log records.
func New(capacity int) *Buffer {
	if capacity <= 0 {
		capacity = 300
	}
	return &Buffer{
		entries: make([]Entry, capacity),
		cap:     capacity,
	}
}

// Add appends a log entry to the ring buffer.
func (b *Buffer) Add(e Entry) {
	b.mu.Lock()
	b.entries[b.next] = e
	b.next = (b.next + 1) % b.cap
	if b.count < b.cap {
		b.count++
	}
	b.mu.Unlock()
}

// List returns matching entries in reverse chronological order (newest first).
func (b *Buffer) List(level, query string, limit int) []Entry {
	if limit <= 0 || limit > b.cap {
		limit = 150
	}
	wantLevel := strings.ToUpper(strings.TrimSpace(level))
	wantQuery := strings.ToLower(strings.TrimSpace(query))

	b.mu.RLock()
	defer b.mu.RUnlock()

	out := make([]Entry, 0, min(limit, b.count))
	for i := 0; i < b.count && len(out) < limit; i++ {
		idx := (b.next - 1 - i + b.cap) % b.cap
		e := b.entries[idx]
		if wantLevel != "" && wantLevel != "ALL" && !levelMatches(e.Level, wantLevel) {
			continue
		}
		if wantQuery != "" && !entryMatchesQuery(e, wantQuery) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func levelMatches(entryLevel, filter string) bool {
	el := strings.ToUpper(entryLevel)
	switch filter {
	case "ERROR":
		return el == "ERROR"
	case "WARN":
		return el == "WARN" || el == "ERROR"
	default:
		return el == filter
	}
}

func entryMatchesQuery(e Entry, q string) bool {
	if strings.Contains(strings.ToLower(e.Msg), q) {
		return true
	}
	for k, v := range e.Attrs {
		if strings.Contains(strings.ToLower(k), q) || strings.Contains(strings.ToLower(v), q) {
			return true
		}
	}
	return false
}

// Wrap returns a slog.Handler that forwards records to inner and also stores them in b.
func (b *Buffer) Wrap(inner slog.Handler) slog.Handler {
	return &teeHandler{
		inner: inner,
		buf:   b,
	}
}

type teeHandler struct {
	inner  slog.Handler
	buf    *Buffer
	attrs  []slog.Attr
	groups []string
}

func (h *teeHandler) Enabled(ctx context.Context, lvl slog.Level) bool {
	if h.inner != nil {
		return h.inner.Enabled(ctx, lvl)
	}
	return lvl >= slog.LevelInfo
}

func (h *teeHandler) Handle(ctx context.Context, r slog.Record) error {
	var err error
	if h.inner != nil {
		err = h.inner.Handle(ctx, r)
	}

	attrs := make(map[string]string)
	prefix := ""
	if len(h.groups) > 0 {
		prefix = strings.Join(h.groups, ".") + "."
	}
	for _, a := range h.attrs {
		if a.Key != "" {
			attrs[prefix+a.Key] = redactAttrValue(a.Key, fmt.Sprint(a.Value.Resolve().Any()))
		}
	}
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "" {
			attrs[prefix+a.Key] = redactAttrValue(a.Key, fmt.Sprint(a.Value.Resolve().Any()))
		}
		return true
	})

	ts := r.Time
	if ts.IsZero() {
		ts = time.Now()
	}
	h.buf.Add(Entry{
		Time:  ts.UTC().Format(time.RFC3339),
		Level: r.Level.String(),
		Msg:   r.Message,
		Attrs: attrs,
	})
	return err
}

func redactAttrValue(key, val string) string {
	k := strings.ToLower(strings.TrimSpace(key))
	for _, sensitive := range []string{"password", "passwd", "secret", "token", "authorization", "api_key", "apikey", "master_key", "cookie"} {
		if k == sensitive || strings.HasSuffix(k, "_"+sensitive) {
			if val == "" {
				return ""
			}
			return "***"
		}
	}
	return val
}

func (h *teeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cp := append([]slog.Attr(nil), h.attrs...)
	cp = append(cp, attrs...)
	var inner slog.Handler
	if h.inner != nil {
		inner = h.inner.WithAttrs(attrs)
	}
	return &teeHandler{
		inner:  inner,
		buf:    h.buf,
		attrs:  cp,
		groups: append([]string(nil), h.groups...),
	}
}

func (h *teeHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	var inner slog.Handler
	if h.inner != nil {
		inner = h.inner.WithGroup(name)
	}
	return &teeHandler{
		inner:  inner,
		buf:    h.buf,
		attrs:  append([]slog.Attr(nil), h.attrs...),
		groups: append(append([]string(nil), h.groups...), name),
	}
}
