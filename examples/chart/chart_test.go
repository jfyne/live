package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/jfyne/live"
)

var (
	socketIDPattern     = regexp.MustCompile(`<body[^>]* live-socket-id="([^"]+)"`)
	chartOptionsPattern = regexp.MustCompile(`(?s)<script[^>]*id="chart-options"[^>]*>(.*?)</script>`)
)

func TestChartGetBroadcastAndCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	baseline := runtime.NumGoroutine()

	mux, engine, err := newMux(ctx, time.Hour)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	srv := httptest.NewServer(mux)
	defer func() {
		srv.CloseClientConnections()
		srv.Close()
		cancel()
	}()

	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(body), `live-update="ignore"`) {
		t.Fatalf("expected live-update=\"ignore\" on chart div")
	}

	optMatch := chartOptionsPattern.FindStringSubmatch(string(body))
	if optMatch == nil {
		t.Fatalf("missing #chart-options script in %s", body)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(optMatch[1]), &parsed); err != nil {
		t.Fatalf("invalid chart-options JSON %q: %v", optMatch[1], err)
	}

	idMatch := socketIDPattern.FindStringSubmatch(string(body))
	if idMatch == nil {
		t.Fatalf("missing live-socket-id in %s", body)
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "?_psid=" + idMatch[1]
	conn, _, err := websocket.Dial(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(-1)

	readEvent := func() live.Event {
		t.Helper()
		rctx, rcancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer rcancel()
		_, b, err := conn.Read(rctx)
		if err != nil {
			t.Fatal(err)
		}
		var ev live.Event
		if err := json.Unmarshal(b, &ev); err != nil {
			t.Fatal(err)
		}
		return ev
	}

	if ev := readEvent(); ev.T != live.EventConnect {
		t.Fatalf("first event = %q, want %q", ev.T, live.EventConnect)
	}

	// Wait until the socket is registered before broadcasting.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := engine.GetSocket(live.SocketID(idMatch[1])); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	wantSales := []int{9, 8, 7, 6, 5, 4, 3, 2, 1}
	if err := engine.Broadcast(regenerate, wantSales); err != nil {
		t.Fatal(err)
	}

	gotPatch := false
	for !gotPatch {
		ev := readEvent()
		if ev.T == live.EventPatch {
			var patches []live.Patch
			if err := json.Unmarshal(ev.Data, &patches); err != nil {
				t.Fatal(err)
			}
			for _, p := range patches {
				if strings.Contains(p.HTML, "[9,8,7,6,5,4,3,2,1]") {
					gotPatch = true
				}
			}
		}
	}

	_ = conn.CloseNow()
	cancel()
	srv.CloseClientConnections()
	srv.Close()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine()-baseline < 6 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("goroutines grew from %d to %d after canceling context", baseline, runtime.NumGoroutine())
}
