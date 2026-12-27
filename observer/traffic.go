package observer

import (
	"bufio"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	defaultTrafficCapacity = 200
	maxDistinctRoutes      = 100
	routeLatencyWindow     = 256
	rpsWindowSeconds       = 10
	maxMethodLen           = 16
	maxPathLen             = 256
)

// RequestEntry represents a single observed HTTP request.
type RequestEntry struct {
	Seq      uint64
	Time     time.Time
	Method   string
	Path     string
	Status   int
	Duration time.Duration
	Bytes    int
}

// RouteSummary aggregates throughput, status codes, and latency per route.
type RouteSummary struct {
	Route     string
	Count     uint64
	Status2xx uint64
	Status3xx uint64
	Status4xx uint64
	Status5xx uint64
	Avg       time.Duration
	P95       time.Duration
	LastSeen  time.Time
}

// TrafficSnapshot is a point-in-time snapshot of observed HTTP traffic.
type TrafficSnapshot struct {
	TotalRequests uint64
	TotalErrors   uint64
	ReqPerSec     float64
	Recent        []RequestEntry
	Routes        []RouteSummary
}

type routeStats struct {
	route     string
	count     uint64
	s2xx      uint64
	s3xx      uint64
	s4xx      uint64
	s5xx      uint64
	totalDur  time.Duration
	lastSeen  time.Time
	latencies [routeLatencyWindow]time.Duration
	latHead   int
	latCount  int
}

type secBucket struct {
	sec   int64
	count uint64
}

// TrafficTracker records recent HTTP requests and bounded per-route statistics.
type TrafficTracker struct {
	mu          sync.RWMutex
	cap         int
	recent      []RequestEntry
	head        int
	count       int
	seq         uint64
	totalErrors uint64
	routes      map[string]*routeStats
	buckets     [rpsWindowSeconds]secBucket
}

// NewTrafficTracker creates a TrafficTracker keeping up to capacity recent
// requests (defaulting to 200 when capacity <= 0).
func NewTrafficTracker(capacity int) *TrafficTracker {
	if capacity <= 0 {
		capacity = defaultTrafficCapacity
	}
	return &TrafficTracker{
		cap:    capacity,
		recent: make([]RequestEntry, capacity),
		routes: map[string]*routeStats{},
	}
}

// Middleware wraps next and records status codes, bytes written, and latency.
// The wrapped ResponseWriter preserves http.Flusher, http.Hijacker, and Unwrap
// so WebSocket upgrades and streaming responses continue to work seamlessly.
func (t *TrafficTracker) Middleware(next http.Handler) http.Handler {
	if t == nil || next == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &responseRecorder{ResponseWriter: w, status: http.StatusOK}
		done := false
		defer func() {
			status := rec.status
			if !done && !rec.wroteHeader {
				status = http.StatusInternalServerError
			}
			t.recordRoute(start, r.Method, r.URL.Path, routeLabel(r, status), status, time.Since(start), rec.bytes)
		}()
		next.ServeHTTP(rec, r)
		done = true
	})
}

func clipString(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return strings.ToValidUTF8(s[:maxBytes], "") + "…"
}

// routeLabel prefers the matched ServeMux pattern (ignoring root catch-all
// patterns) and collapses unmatched 404s so scanner paths cannot fill the table.
func routeLabel(r *http.Request, status int) string {
	if p := r.Pattern; p != "" && p != "/" && !strings.HasSuffix(p, " /") {
		return normalizeRoute(p)
	}
	if status == http.StatusNotFound {
		return "(not found)"
	}
	return normalizeRoute(r.URL.Path)
}

func (t *TrafficTracker) record(at time.Time, method, path string, status int, dur time.Duration, bytes int) {
	t.recordRoute(at, method, path, normalizeRoute(path), status, dur, bytes)
}

func (t *TrafficTracker) recordRoute(at time.Time, method, path, normRoute string, status int, dur time.Duration, bytes int) {
	method = clipString(method, maxMethodLen)
	path = clipString(path, maxPathLen)
	normRoute = clipString(normRoute, maxPathLen)

	t.mu.Lock()
	defer t.mu.Unlock()

	t.seq++
	entry := RequestEntry{
		Seq:      t.seq,
		Time:     at,
		Method:   method,
		Path:     path,
		Status:   status,
		Duration: dur,
		Bytes:    bytes,
	}
	t.recent[t.head] = entry
	t.head = (t.head + 1) % t.cap
	if t.count < t.cap {
		t.count++
	}
	if status >= 400 {
		t.totalErrors++
	}

	// Count at completion so slow (>=10s) or out-of-order requests never reset a newer bucket.
	sec := at.Add(dur).Unix()
	slot := int(sec % rpsWindowSeconds)
	if slot < 0 {
		slot += rpsWindowSeconds
	}
	if t.buckets[slot].sec < sec {
		t.buckets[slot] = secBucket{sec: sec, count: 1}
	} else if t.buckets[slot].sec == sec {
		t.buckets[slot].count++
	}

	rs, ok := t.routes[normRoute]
	if !ok {
		if len(t.routes) >= maxDistinctRoutes {
			normRoute = "other"
			rs, ok = t.routes[normRoute]
		}
		if !ok {
			rs = &routeStats{route: normRoute}
			t.routes[normRoute] = rs
		}
	}
	rs.count++
	rs.totalDur += dur
	rs.lastSeen = at
	rs.latencies[rs.latHead] = dur
	rs.latHead = (rs.latHead + 1) % routeLatencyWindow
	if rs.latCount < routeLatencyWindow {
		rs.latCount++
	}
	switch {
	case status >= 500:
		rs.s5xx++
	case status >= 400:
		rs.s4xx++
	case status >= 300:
		rs.s3xx++
	case status >= 200:
		rs.s2xx++
	}
}

// Snapshot returns a copy of recent requests (newest first), per-route
// aggregates sorted by count descending, and rolling requests-per-second.
func (t *TrafficTracker) Snapshot() TrafficSnapshot {
	if t == nil {
		return TrafficSnapshot{}
	}
	nowSec := time.Now().Unix()

	t.mu.RLock()
	defer t.mu.RUnlock()

	var windowTotal uint64
	for _, b := range t.buckets {
		if nowSec-b.sec >= 0 && nowSec-b.sec < rpsWindowSeconds {
			windowTotal += b.count
		}
	}

	recent := make([]RequestEntry, t.count)
	for i := range t.count {
		idx := (t.head - 1 - i + t.cap) % t.cap
		recent[i] = t.recent[idx]
	}

	routes := make([]RouteSummary, 0, len(t.routes))
	scratch := make([]time.Duration, 0, routeLatencyWindow)
	for _, rs := range t.routes {
		avg := time.Duration(0)
		if rs.count > 0 {
			avg = rs.totalDur / time.Duration(rs.count)
		}
		scratch = scratch[:rs.latCount]
		copy(scratch, rs.latencies[:rs.latCount])
		slices.Sort(scratch)
		var p95 time.Duration
		if len(scratch) > 0 {
			idx := int(float64(len(scratch)-1) * 0.95)
			p95 = scratch[idx]
		}
		routes = append(routes, RouteSummary{
			Route:     rs.route,
			Count:     rs.count,
			Status2xx: rs.s2xx,
			Status3xx: rs.s3xx,
			Status4xx: rs.s4xx,
			Status5xx: rs.s5xx,
			Avg:       avg,
			P95:       p95,
			LastSeen:  rs.lastSeen,
		})
	}
	slices.SortFunc(routes, func(a, b RouteSummary) int {
		if a.Count != b.Count {
			if a.Count > b.Count {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Route, b.Route)
	})

	return TrafficSnapshot{
		TotalRequests: t.seq,
		TotalErrors:   t.totalErrors,
		ReqPerSec:     float64(windowTotal) / float64(rpsWindowSeconds),
		Recent:        recent,
		Routes:        routes,
	}
}

// Clear resets all recorded HTTP traffic and route statistics.
func (t *TrafficTracker) Clear() {
	if t == nil {
		return
	}
	t.mu.Lock()
	clear(t.recent)
	t.head = 0
	t.count = 0
	t.seq = 0
	t.totalErrors = 0
	clear(t.routes)
	clear(t.buckets[:])
	t.mu.Unlock()
}

func normalizeRoute(path string) string {
	if path == "" || path == "/" {
		return "/"
	}
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if p == "" {
			continue
		}
		if isIDSegment(p) {
			parts[i] = ":id"
		}
	}
	return strings.Join(parts, "/")
}

func isIDSegment(s string) bool {
	if len(s) == 0 {
		return false
	}
	allDigits := true
	for i := range len(s) {
		c := s[i]
		if c < '0' || c > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		return true
	}
	// Collapse UUID-like or long hex tokens to keep route cardinality bounded.
	if len(s) >= 16 {
		hexOrDash := true
		for i := range len(s) {
			c := s[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') || c == '-') {
				hexOrDash = false
				break
			}
		}
		return hexOrDash
	}
	return false
}

type responseRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	bytes       int
}

func (r *responseRecorder) WriteHeader(code int) {
	if r.wroteHeader {
		return
	}
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		r.ResponseWriter.WriteHeader(code)
		return
	}
	r.status = code
	r.wroteHeader = true
	r.ResponseWriter.WriteHeader(code)
}

func (r *responseRecorder) Write(p []byte) (int, error) {
	if !r.wroteHeader {
		r.wroteHeader = true
	}
	n, err := r.ResponseWriter.Write(p)
	r.bytes += n
	return n, err
}

func (r *responseRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *responseRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("underlying ResponseWriter does not support hijacking")
	}
	return h.Hijack()
}

func (r *responseRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}
