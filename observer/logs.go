package observer

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

const (
	defaultLogCapacity = 500
	maxLogMsgLen       = 1024
	maxLogAttrsLen     = 2048
)

// LogEntry is a single structured log record captured by LogBuffer.
type LogEntry struct {
	Seq     uint64
	Time    time.Time
	Level   slog.Level
	Message string
	Attrs   string
}

// LogBuffer is a thread-safe bounded ring buffer of structured slog entries.
type LogBuffer struct {
	mu      sync.RWMutex
	cap     int
	entries []LogEntry
	head    int
	count   int
	seq     uint64
}

// NewLogBuffer creates a LogBuffer retaining up to capacity most recent entries.
// If capacity <= 0, a default of 500 entries is used.
func NewLogBuffer(capacity int) *LogBuffer {
	if capacity <= 0 {
		capacity = defaultLogCapacity
	}
	return &LogBuffer{
		cap:     capacity,
		entries: make([]LogEntry, capacity),
	}
}

// Wrap returns an slog.Handler that records every log entry into b while also
// forwarding it to next (if non-nil).
//
// Do not pass slog.Default().Handler() as next when calling slog.SetDefault
// with the returned handler: slog's built-in default handler writes through
// the log package, which SetDefault redirects back into the new handler and
// deadlocks. Pass a concrete handler such as slog.NewTextHandler(os.Stderr, nil).
func (b *LogBuffer) Wrap(next slog.Handler) slog.Handler {
	return &bufferHandler{
		buf:  b,
		next: next,
	}
}

// Record appends a log entry directly to the buffer.
func (b *LogBuffer) Record(t time.Time, level slog.Level, msg, attrs string) {
	if b == nil {
		return
	}
	if t.IsZero() {
		t = time.Now()
	}
	msg = clipString(msg, maxLogMsgLen)
	attrs = clipString(attrs, maxLogAttrsLen)
	b.mu.Lock()
	b.seq++
	entry := LogEntry{
		Seq:     b.seq,
		Time:    t,
		Level:   level,
		Message: msg,
		Attrs:   attrs,
	}
	b.entries[b.head] = entry
	b.head = (b.head + 1) % b.cap
	if b.count < b.cap {
		b.count++
	}
	b.mu.Unlock()
}

// Entries returns matching entries ordered newest first.
// Entries below minLevel are omitted. If query is non-empty, only entries
// whose message or formatted attributes contain query (case-insensitive) match.
// If limit <= 0, all matching entries in the buffer are returned.
func (b *LogBuffer) Entries(minLevel slog.Level, query string, limit int) []LogEntry {
	if b == nil {
		return nil
	}
	q := strings.ToLower(strings.TrimSpace(query))

	b.mu.RLock()
	defer b.mu.RUnlock()

	if b.count == 0 {
		return nil
	}
	out := make([]LogEntry, 0, min(b.count, max(limit, 16)))
	for i := range b.count {
		idx := (b.head - 1 - i + b.cap) % b.cap
		e := b.entries[idx]
		if e.Level < minLevel {
			continue
		}
		if q != "" &&
			!strings.Contains(strings.ToLower(e.Message), q) &&
			!strings.Contains(strings.ToLower(e.Attrs), q) {
			continue
		}
		out = append(out, e)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// Total returns the total number of log records captured since creation or Clear.
func (b *LogBuffer) Total() uint64 {
	if b == nil {
		return 0
	}
	b.mu.RLock()
	total := b.seq
	b.mu.RUnlock()
	return total
}

// Clear removes all buffered entries and resets the sequence counter.
func (b *LogBuffer) Clear() {
	if b == nil {
		return
	}
	b.mu.Lock()
	clear(b.entries)
	b.head = 0
	b.count = 0
	b.seq = 0
	b.mu.Unlock()
}

type bufferHandler struct {
	buf    *LogBuffer
	next   slog.Handler
	groups []string
	prefix string // attrs already formatted with the groups open at WithAttrs time
}

func (h *bufferHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if h.next != nil {
		return h.next.Enabled(ctx, level)
	}
	return true
}

func (h *bufferHandler) Handle(ctx context.Context, r slog.Record) error {
	var sb strings.Builder
	sb.WriteString(h.prefix)
	r.Attrs(func(a slog.Attr) bool {
		appendAttr(&sb, h.groups, a)
		return sb.Len() <= maxLogAttrsLen
	})
	h.buf.Record(r.Time, r.Level, r.Message, sb.String())
	if h.next != nil {
		return h.next.Handle(ctx, r)
	}
	return nil
}

func (h *bufferHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	var sb strings.Builder
	sb.WriteString(h.prefix)
	for _, a := range attrs {
		appendAttr(&sb, h.groups, a)
		if sb.Len() > maxLogAttrsLen {
			break
		}
	}
	var next slog.Handler
	if h.next != nil {
		next = h.next.WithAttrs(attrs)
	}
	return &bufferHandler{
		buf:    h.buf,
		next:   next,
		groups: h.groups,
		prefix: clipString(sb.String(), maxLogAttrsLen),
	}
}

func (h *bufferHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	groups := make([]string, len(h.groups)+1)
	copy(groups, h.groups)
	groups[len(h.groups)] = name
	var next slog.Handler
	if h.next != nil {
		next = h.next.WithGroup(name)
	}
	return &bufferHandler{
		buf:    h.buf,
		next:   next,
		groups: groups,
		prefix: h.prefix,
	}
}

func appendAttr(sb *strings.Builder, groups []string, a slog.Attr) {
	if sb.Len() > maxLogAttrsLen {
		return
	}
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return
	}
	if a.Value.Kind() == slog.KindGroup {
		subGroups := groups
		if a.Key != "" {
			subGroups = make([]string, len(groups)+1)
			copy(subGroups, groups)
			subGroups[len(groups)] = a.Key
		}
		for _, sub := range a.Value.Group() {
			appendAttr(sb, subGroups, sub)
			if sb.Len() > maxLogAttrsLen {
				return
			}
		}
		return
	}
	if sb.Len() > 0 {
		sb.WriteByte(' ')
	}
	for _, g := range groups {
		sb.WriteString(g)
		sb.WriteByte('.')
	}
	sb.WriteString(a.Key)
	sb.WriteByte('=')
	if a.Value.Kind() == slog.KindString {
		sb.WriteString(clipString(a.Value.String(), maxLogAttrsLen))
		return
	}
	fmt.Fprint(sb, a.Value)
}
