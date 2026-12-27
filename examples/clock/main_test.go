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

var socketIDPattern = regexp.MustCompile(`<body[^>]* live-socket-id="([^"]+)"`)

func TestClockGetAndTick(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	mux, err := newMux(ctx, 20*time.Millisecond)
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

	baseline := runtime.NumGoroutine()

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
	if !regexp.MustCompile(`<time[^>]*>\d{2}:\d{2}:\d{2}</time>`).Match(body) {
		t.Fatalf("expected formatted time in %s", body)
	}
	m := socketIDPattern.FindStringSubmatch(string(body))
	if m == nil {
		t.Fatalf("missing live-socket-id in %s", body)
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "?_psid=" + m[1]
	conn, _, err := websocket.Dial(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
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

	timePattern := regexp.MustCompile(`\b\d{2}:\d{2}:\d{2}\b`)
	initialMatch := timePattern.FindString(string(body))
	if initialMatch == "" {
		t.Fatalf("missing initial HH:MM:SS in %s", body)
	}

	// Verify live ticks emit an EventPatch with a changed timestamp.
	tickChanged := false
	tickDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(tickDeadline) {
		ev := readEvent()
		if ev.T != live.EventPatch {
			continue
		}
		var patches []live.Patch
		if err := json.Unmarshal(ev.Data, &patches); err != nil {
			t.Fatal(err)
		}
		for _, p := range patches {
			if m := timePattern.FindString(p.HTML); m != "" && m != initialMatch {
				tickChanged = true
				break
			}
		}
		if tickChanged {
			break
		}
	}
	if !tickChanged {
		t.Errorf("expected clock patch timestamp to advance from %q", initialMatch)
	}
	_ = conn.CloseNow()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine()-baseline < 6 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("goroutines grew from %d to %d after disconnect", baseline, runtime.NumGoroutine())
}

func TestClockInvalidSelfPayload(t *testing.T) {
	ctx := t.Context()

	h, err := newHandler(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	e := live.NewHttpHandler(ctx, h)
	srv := httptest.NewServer(e)
	defer srv.Close()

	sock := live.NewSocket(ctx, e, "clock-test")
	sock.Assign(clock{Time: time.Unix(0, 0)})
	e.AddSocket(sock)

	// Should log an error rather than panic on invalid payload type.
	if err := sock.Self(ctx, tick, "not-a-time"); err != nil {
		t.Fatalf("Self returned unexpected error: %v", err)
	}
	if got := sock.Assigns().(clock).Time; !got.Equal(time.Unix(0, 0)) {
		t.Errorf("clock time changed to %v on invalid payload", got)
	}
}
