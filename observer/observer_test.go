package observer

import (
	"context"
	"encoding/json"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
	if !strings.Contains(all[0].Attrs, "req.id=4") || !strings.Contains(all[0].Attrs, "svc=api") {
		t.Fatalf("expected grouped attrs, got %q", all[0].Attrs)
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
