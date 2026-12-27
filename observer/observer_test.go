package observer

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/jfyne/live"
)

func TestLogBufferWrapAndFilter(t *testing.T) {
	buf := NewLogBuffer(3)
	logger := slog.New(buf.Wrap(nil)).With("svc", "api").WithGroup("req")
	logger.Debug("first", "id", 1)
	logger.Info("second", "id", 2)
	logger.Warn("third warning", "id", 3)
	logger.Error("fourth failure", "id", 4)

	if buf.Total() != 4 {
		t.Fatalf("expected total 4, got %d", buf.Total())
	}
	all := buf.Entries(slog.LevelDebug, "", 0)
	if len(all) != 3 {
		t.Fatalf("expected ring capacity 3, got %d", len(all))
	}
	if all[0].Message != "fourth failure" || all[2].Message != "second" {
		t.Fatalf("unexpected ring ordering: %+v", all)
	}
	if got, want := all[0].Attrs, "svc=api req.id=4"; got != want {
		t.Fatalf("attrs = %q, want %q (attrs set before WithGroup stay ungrouped)", got, want)
	}

	warns := buf.Entries(slog.LevelWarn, "", 0)
	if len(warns) != 2 {
		t.Fatalf("expected 2 warn+ entries, got %d", len(warns))
	}
	searched := buf.Entries(slog.LevelDebug, "WARNING", 0)
	if len(searched) != 1 || searched[0].Message != "third warning" {
		t.Fatalf("unexpected search result: %+v", searched)
	}

	buf.Clear()
	if buf.Total() != 0 || len(buf.Entries(slog.LevelDebug, "", 0)) != 0 {
		t.Fatalf("expected empty buffer after Clear")
	}
}

func TestTrafficTrackerMiddlewareAndNormalization(t *testing.T) {
	tt := NewTrafficTracker(3)
	mux := http.NewServeMux()
	mux.HandleFunc("/items/123", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/items/456", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	})
	srv := httptest.NewServer(tt.Middleware(mux))
	defer srv.Close()

	for _, path := range []string{"/items/123", "/items/456", "/items/123", "/items/456"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
	}

	snap := tt.Snapshot()
	if snap.TotalRequests != 4 || snap.TotalErrors != 2 {
		t.Fatalf("unexpected totals: %+v", snap)
	}
	if len(snap.Recent) != 3 {
		t.Fatalf("expected ring capacity 3, got %d", len(snap.Recent))
	}
	if len(snap.Routes) != 1 || snap.Routes[0].Route != "/items/:id" {
		t.Fatalf("expected normalized /items/:id route, got %+v", snap.Routes)
	}
	r := snap.Routes[0]
	if r.Count != 4 || r.Status2xx != 2 || r.Status5xx != 2 {
		t.Fatalf("unexpected route counters: %+v", r)
	}

	tt.Clear()
	if got := tt.Snapshot(); got.TotalRequests != 0 || len(got.Recent) != 0 {
		t.Fatalf("expected empty traffic snapshot after Clear, got %+v", got)
	}
}

func TestLogBufferClipsLongEntries(t *testing.T) {
	buf := NewLogBuffer(2)
	long := strings.Repeat("x", 1<<20)
	slog.New(buf.Wrap(nil)).With("a", long).Info(long, "b", long)
	e := buf.Entries(slog.LevelDebug, "", 0)[0]
	if len(e.Message) > maxLogMsgLen+8 || len(e.Attrs) > maxLogAttrsLen+8 {
		t.Fatalf("entry not clipped: message=%d attrs=%d bytes", len(e.Message), len(e.Attrs))
	}
}

func TestTrafficTrackerPreservesInformationalResponses(t *testing.T) {
	tt := NewTrafficTracker(1)
	srv := httptest.NewServer(tt.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusNotFound)
	})))
	defer srv.Close()

	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("client status = %d, want 404", resp.StatusCode)
	}
	if got := tt.Snapshot().Recent[0].Status; got != http.StatusNotFound {
		t.Fatalf("recorded status = %d, want 404", got)
	}
}

func TestTrafficTrackerGroupsUnmatchedRequests(t *testing.T) {
	tt := NewTrafficTracker(10)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /checkout/{slug}", func(http.ResponseWriter, *http.Request) {})
	h := tt.Middleware(mux)
	get := func(path string) {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	for i := range 2 * maxDistinctRoutes {
		get(fmt.Sprintf("/scan-%dx.php", i))
	}
	for i := range 5 {
		get(fmt.Sprintf("/checkout/item-%d", i))
	}
	get("/" + strings.Repeat("z", 1<<16))

	snap := tt.Snapshot()
	counts := map[string]uint64{}
	for _, r := range snap.Routes {
		counts[r.Route] = r.Count
	}
	if len(counts) != 2 || counts["GET /checkout/{slug}"] != 5 || counts["(not found)"] != 2*maxDistinctRoutes+1 {
		t.Fatalf("unexpected routes: %v", counts)
	}
	if got := len(snap.Recent[0].Path); got > maxPathLen+8 {
		t.Fatalf("path not clipped: %d bytes", got)
	}
}

func TestTrafficTrackerSlowRequestKeepsRate(t *testing.T) {
	tt := NewTrafficTracker(10)
	now := time.Now()
	for range 100 {
		tt.record(now, http.MethodGet, "/fast", http.StatusOK, 0, 0)
	}
	before := tt.Snapshot().ReqPerSec
	// Started a full window ago, so its start second shares a bucket with now.
	tt.record(now.Add(-rpsWindowSeconds*time.Second), http.MethodGet, "/slow", http.StatusOK, rpsWindowSeconds*time.Second, 0)
	after := tt.Snapshot().ReqPerSec
	if after <= before {
		t.Fatalf("slow request must count when it completes: req/s went from %v to %v", before, after)
	}
	// A record from an older window must not reset the newer bucket.
	tt.record(now.Add(-rpsWindowSeconds*time.Second), http.MethodGet, "/late", http.StatusOK, 0, 0)
	if got := tt.Snapshot().ReqPerSec; got != after {
		t.Fatalf("late record changed req/s from %v to %v", after, got)
	}
}

func TestTrafficTrackerRecordsPanics(t *testing.T) {
	tt := NewTrafficTracker(1)
	h := tt.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	func() {
		defer func() {
			if recover() == nil {
				t.Error("middleware must not swallow the panic")
			}
		}()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	if snap := tt.Snapshot(); snap.TotalRequests != 1 || snap.TotalErrors != 1 || snap.Recent[0].Status != 500 {
		t.Fatalf("panic not recorded as a 500: %+v", snap)
	}
}

func TestCollectGoroutinesIgnoresLabels(t *testing.T) {
	started, stop := make(chan struct{}), make(chan struct{})
	defer close(stop)
	go pprof.Do(context.Background(), pprof.Labels("tenant", "acme"), func(context.Context) {
		labelledWorker(started, stop)
	})
	<-started

	groups, _ := CollectGoroutines()
	for _, g := range groups {
		if strings.Contains(g.Stack, "labelledWorker") {
			if !strings.HasSuffix(g.TopFunc, "labelledWorker") || g.TopFile == "" || strings.Contains(g.Stack, "acme") {
				t.Fatalf("labels parsed as a frame: %+v", g)
			}
			return
		}
	}
	t.Fatal("labelled goroutine not found")
}

func labelledWorker(started, stop chan struct{}) {
	close(started)
	<-stop
}

func TestSocketsTabCapsRows(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	engine := live.NewHttpHandler(ctx, live.NewHandler())
	for i := range maxSocketRows + 5 {
		engine.AddSocket(live.NewSocket(ctx, engine, live.SocketID(fmt.Sprintf("sock-%04d", i))))
	}
	dash, err := New(ctx, WithEngine("app", engine), WithIncludeSelf(false))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	get := func(query string) string {
		rec := httptest.NewRecorder()
		dash.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/"+query, nil))
		return rec.Body.String()
	}
	body := get("?tab=sockets")
	if got := strings.Count(body, `live-value-id="sock-`); got != maxSocketRows {
		t.Fatalf("rendered %d rows, want %d", got, maxSocketRows)
	}
	if !strings.Contains(body, "5 more matching sockets hidden") {
		t.Fatal("missing hidden sockets notice")
	}
	if body := get("?tab=sockets&q=sock-0204"); strings.Count(body, `live-value-id="sock-`) != 1 {
		t.Fatal("filter must reach sockets beyond the row cap")
	}
	if body := get("?tab=goroutines"); !strings.Contains(body, "Goroutine Groups") || strings.Contains(body, "sockets hidden") {
		t.Fatal("goroutines tab did not render cleanly")
	}
}

func TestFilterReplacesURL(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dash, err := New(ctx)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv := httptest.NewServer(dash)
	defer srv.Close()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/?tab=sockets", nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	conn.SetReadLimit(-1)
	wsWaitFor(t, ctx, conn, live.EventConnect)
	wsWriteEvent(t, ctx, conn, live.Event{T: "observer--filter", ID: 1, Data: mustJSON(t, map[string]string{"q": "abc"})})

	rCtx, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	for {
		_, data, err := conn.Read(rCtx)
		if err != nil {
			t.Fatalf("waiting for replace-url: %v", err)
		}
		var ev live.Event
		if err := json.Unmarshal(data, &ev); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if ev.T == live.EventParams {
			t.Fatal("filter must not push a history entry")
		}
		if ev.T == "replace-url" {
			if got, want := string(ev.Data), `"q=abc\u0026tab=sockets"`; got != want {
				t.Fatalf("replace-url = %s, want %s", got, want)
			}
			return
		}
	}
}

func TestCollectGoroutinesAndSVG(t *testing.T) {
	groups, total := CollectGoroutines()
	if total <= 0 || len(groups) == 0 {
		t.Fatalf("expected live goroutine groups, got total=%d groups=%d", total, len(groups))
	}
	for _, g := range groups {
		if g.ID == "" || g.Count <= 0 || g.TopFunc == "" {
			t.Fatalf("invalid goroutine group: %+v", g)
		}
		if strings.HasPrefix(g.TopFunc, "0x") {
			t.Fatalf("expected parsed function name, got PC address: %+v", g)
		}
	}

	emptySVG := string(SparklineSVG(nil, "#38bdf8"))
	if !strings.Contains(emptySVG, "<svg") {
		t.Fatalf("expected valid empty sparkline svg, got %q", emptySVG)
	}
	flatSVG := string(SparklineSVG([]float64{5, 5, 5}, "#38bdf8"))
	if !strings.Contains(flatSVG, "<polyline") {
		t.Fatalf("expected polyline in flat sparkline, got %q", flatSVG)
	}
	varSVG := string(SparklineSVG([]float64{1, 4, 2, 8}, "#38bdf8"))
	if !strings.Contains(varSVG, "<polygon") || !strings.Contains(varSVG, "<polyline") {
		t.Fatalf("expected polygon and polyline in sparkline, got %q", varSVG)
	}
	memSVG := string(MemoryBarSVG(100, 200, 50, 150))
	if !strings.Contains(memSVG, "<svg") || !strings.Contains(memSVG, "<rect") {
		t.Fatalf("expected valid memory bar svg, got %q", memSVG)
	}
}

func TestParseGoroutineProfileFormat(t *testing.T) {
	raw := strings.Join([]string{
		"goroutine profile: total 3",
		"3 @ 0x440e11 0x82f58d 0x834070",
		"#\t0x440e10\truntime.gopark+0xca\t\t\t\t/usr/lib/go/src/runtime/proc.go:460",
		"#\t0x82f58c\tgithub.com/jfyne/live.(*Socket).operate+0x26d\t/home/dev/live/socket.go:192",
		"#\t0x83406f\tgithub.com/jfyne/live.(*Engine)._serveWS+0x1b0\t/home/dev/live/engine.go:898",
		"",
	}, "\n")

	groups, total := parseGoroutineProfile(raw)
	if total != 3 || len(groups) != 1 {
		t.Fatalf("expected 1 group with total 3, got total=%d groups=%+v", total, groups)
	}
	g := groups[0]
	if g.TopFunc != "github.com/jfyne/live.(*Socket).operate" {
		t.Fatalf("unexpected TopFunc: %q", g.TopFunc)
	}
	if strings.HasPrefix(g.TopFunc, "0x") {
		t.Fatalf("TopFunc must not be a PC address: %q", g.TopFunc)
	}
	if g.TopFile != "live/socket.go:192" {
		t.Fatalf("unexpected TopFile: %q", g.TopFile)
	}
	if g.Category != "live" {
		t.Fatalf("unexpected Category: %q", g.Category)
	}
	if strings.Contains(g.Stack, "#\t0x") {
		t.Fatalf("formatted stack should not contain raw '#\\t0x' prefix: %q", g.Stack)
	}
	for _, want := range []string{
		"runtime.gopark\n    /usr/lib/go/src/runtime/proc.go:460",
		"github.com/jfyne/live.(*Socket).operate\n    /home/dev/live/socket.go:192",
		"github.com/jfyne/live.(*Engine)._serveWS\n    /home/dev/live/engine.go:898",
	} {
		if !strings.Contains(g.Stack, want) {
			t.Fatalf("stack missing %q:\n%s", want, g.Stack)
		}
	}
}

func TestDashboardEndToEndAndReadOnly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	logs := NewLogBuffer(50)
	traffic := NewTrafficTracker(50)

	// Target engine watched by observer.
	targetHandler := live.NewHandler(
		live.WithTemplateRenderer(template.Must(template.New("t").Parse(`<div>{{.Assigns}}</div>`))),
	)
	targetHandler.MountHandler = func(_ context.Context, _ *live.Socket) (any, error) { return "ok", nil }
	targetEngine := live.NewHttpHandler(ctx, targetHandler)

	dash, err := New(
		ctx,
		WithTitle("Test Observer"),
		WithEngine("target", targetEngine),
		WithLogBuffer(logs),
		WithTrafficTracker(traffic),
		WithSampleInterval(250*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("New dashboard: %v", err)
	}

	mux := http.NewServeMux()
	mux.Handle("/target", targetEngine)
	mux.Handle("/", dash)

	// Wrapping in TrafficTracker.Middleware verifies http.Hijacker works for WebSockets.
	srv := httptest.NewServer(traffic.Middleware(mux))
	defer srv.Close()

	// Check /live.js serves JavaScript.
	jsResp, err := http.Get(srv.URL + "/live.js")
	if err != nil {
		t.Fatalf("GET /live.js: %v", err)
	}
	jsBody, _ := io.ReadAll(jsResp.Body)
	jsResp.Body.Close()
	if jsResp.StatusCode != http.StatusOK || len(jsBody) == 0 {
		t.Fatalf("unexpected /live.js response: status=%d len=%d", jsResp.StatusCode, len(jsBody))
	}

	// Check initial GET across all tabs.
	for _, tab := range []string{"", "?tab=sockets", "?tab=goroutines", "?tab=logs", "?tab=system"} {
		resp, err := http.Get(srv.URL + "/" + tab)
		if err != nil {
			t.Fatalf("GET /%s: %v", tab, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /%s status=%d body=%s", tab, resp.StatusCode, string(body))
		}
		if !strings.Contains(string(body), "Test Observer") {
			t.Fatalf("GET /%s missing title", tab)
		}
	}

	// Connect a target socket.
	targetWSURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/target"
	tConn, _, err := websocket.Dial(ctx, targetWSURL, nil)
	if err != nil {
		t.Fatalf("dial target: %v", err)
	}
	defer tConn.Close(websocket.StatusNormalClosure, "")
	wsWaitFor(t, ctx, tConn, live.EventConnect)

	// Connect an observer WebSocket.
	obsWSURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/"
	oConn, _, err := websocket.Dial(ctx, obsWSURL, nil)
	if err != nil {
		t.Fatalf("dial observer: %v", err)
	}
	defer oConn.Close(websocket.StatusNormalClosure, "")
	wsWaitFor(t, ctx, oConn, live.EventConnect)

	// Switch to goroutines tab and inspect a group (mounts stack-drawer child).
	groups, _ := CollectGoroutines()
	if len(groups) == 0 {
		t.Fatal("expected goroutine groups")
	}
	wsWriteEvent(t, ctx, oConn, live.Event{T: live.EventParams, ID: 1, Data: mustJSON(t, map[string]string{
		"tab":   "goroutines",
		"group": groups[0].ID,
	})})
	wsWaitFor(t, ctx, oConn, live.EventAck)

	// Close stack drawer via child component event.
	wsWriteEvent(t, ctx, oConn, live.Event{T: "stack-drawer--close", ID: 2})
	wsWaitFor(t, ctx, oConn, live.EventAck)

	// Trigger GC.
	wsWriteEvent(t, ctx, oConn, live.Event{T: "observer--trigger-gc", ID: 3})
	wsWaitFor(t, ctx, oConn, live.EventAck)

	// Disconnect target socket from observer.
	targetSnap := targetEngine.Snapshot()
	if targetSnap.ActiveSockets != 1 {
		t.Fatalf("expected 1 target socket, got %d", targetSnap.ActiveSockets)
	}
	wsWriteEvent(t, ctx, oConn, live.Event{T: "observer--disconnect-socket", ID: 4, Data: mustJSON(t, map[string]string{
		"engine": "target",
		"id":     string(targetSnap.Sockets[0].ID),
	})})
	wsWaitFor(t, ctx, oConn, live.EventAck)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if targetEngine.Snapshot().ActiveSockets == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := targetEngine.Snapshot().ActiveSockets; got != 0 {
		t.Fatalf("expected target socket to be disconnected, got %d active", got)
	}

	// Verify WebSocket upgrade requests are excluded from HTTP traffic stats.
	// Only the 1 /live.js + 5 initial tab GETs = 6 HTTP requests should be recorded.
	if ts := traffic.Snapshot(); ts.TotalRequests != 6 {
		t.Fatalf("expected 6 HTTP requests (no WS upgrades), got %d: %+v", ts.TotalRequests, ts.Recent)
	}

	// Verify read-only mode hides and refuses mutating actions.
	roDash, err := New(ctx, WithActions(false), WithEngine("target", targetEngine), WithLogBuffer(logs))
	if err != nil {
		t.Fatalf("New read-only dashboard: %v", err)
	}
	logs.Record(time.Now(), slog.LevelInfo, "keep me", "")
	roSrv := httptest.NewServer(roDash)
	defer roSrv.Close()

	roResp, err := http.Get(roSrv.URL)
	if err != nil {
		t.Fatalf("GET read-only: %v", err)
	}
	roBody, _ := io.ReadAll(roResp.Body)
	roResp.Body.Close()
	if strings.Contains(string(roBody), "Trigger GC") {
		t.Fatalf("read-only dashboard should hide Trigger GC button")
	}

	roConn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(roSrv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial read-only observer: %v", err)
	}
	defer roConn.Close(websocket.StatusNormalClosure, "")
	wsWaitFor(t, ctx, roConn, live.EventConnect)
	wsWriteEvent(t, ctx, roConn, live.Event{T: "observer--clear-logs", ID: 1})
	wsWaitFor(t, ctx, roConn, live.EventAck)
	if logs.Total() == 0 {
		t.Fatalf("read-only dashboard must not clear logs")
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

func wsWriteEvent(t *testing.T, ctx context.Context, conn *websocket.Conn, ev live.Event) {
	t.Helper()
	b := mustJSON(t, ev)
	if err := conn.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatalf("write %s: %v", ev.T, err)
	}
}

func wsWaitFor(t *testing.T, ctx context.Context, conn *websocket.Conn, want string) {
	t.Helper()
	rCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for {
		_, data, err := conn.Read(rCtx)
		if err != nil {
			t.Fatalf("read waiting for %q: %v", want, err)
		}
		var ev live.Event
		if err := json.Unmarshal(data, &ev); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if ev.T == want {
			return
		}
	}
}
