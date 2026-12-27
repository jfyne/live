package components

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/jfyne/live"
	"github.com/jfyne/live/page"
)

var socketIDPattern = regexp.MustCompile(`<body[^>]* live-socket-id="([^"]+)"`)

func TestNewClockState(t *testing.T) {
	if _, err := NewClockState(""); err == nil {
		t.Error("expected error for empty timezone")
	}
	if _, err := NewClockState("   "); err == nil {
		t.Error("expected error for whitespace timezone")
	}
	if _, err := NewClockState("Mars/Olympus_Mons"); err == nil {
		t.Error("expected error for invalid timezone")
	}
	cs, err := NewClockState(" UTC ")
	if err != nil {
		t.Fatalf("unexpected error for UTC: %v", err)
	}
	if cs.TZ != "UTC" {
		t.Errorf("TZ = %q, want UTC", cs.TZ)
	}
	later := time.Unix(100, 0).UTC()
	updated := cs.Update(later)
	if updated.FormattedTime() != "00:01:40" {
		t.Errorf("FormattedTime() = %q, want 00:01:40", updated.FormattedTime())
	}
}

func TestPageComponentValidateAddTickAndRemoveClock(t *testing.T) {
	ctx := t.Context()

	h := live.NewHandler(
		page.WithRoot(func(_ context.Context, _ *live.Socket) (page.AnyComponent, error) {
			return NewPageWithInterval("app", "Clocks", 20*time.Millisecond)
		}),
	)
	srv := httptest.NewServer(live.NewHttpHandler(ctx, h))
	defer srv.Close()

	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "World Clocks") {
		t.Fatalf("unexpected body: %s", body)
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

	var writeMu sync.Mutex
	send := func(id int, typ string, data map[string]string) string {
		t.Helper()
		payload, _ := json.Marshal(data)
		msg, _ := json.Marshal(live.Event{T: typ, ID: id, Data: payload})
		writeMu.Lock()
		err := conn.Write(t.Context(), websocket.MessageText, msg)
		writeMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		var html strings.Builder
		for {
			ev := readEvent()
			if ev.T == live.EventError {
				t.Fatalf("unexpected EventError: %s", ev.Data)
			}
			if ev.T == live.EventPatch {
				var patches []live.Patch
				if err := json.Unmarshal(ev.Data, &patches); err != nil {
					t.Fatal(err)
				}
				for _, p := range patches {
					html.WriteString(p.HTML)
				}
			}
			if ev.T == live.EventAck && ev.ID == id {
				return html.String()
			}
		}
	}

	if got := send(1, "app--"+validateTZ, map[string]string{"tz": "   "}); !strings.Contains(got, "Timezone is required") {
		t.Errorf("empty tz patch = %q, want Timezone is required", got)
	}
	if got := send(2, "app--"+validateTZ, map[string]string{"tz": "Invalid/Zone"}); !strings.Contains(got, "does not exist") {
		t.Errorf("invalid tz patch = %q, want validation error", got)
	}
	if got := send(3, "app--"+validateTZ, map[string]string{"tz": " UTC "}); strings.Contains(got, "does not exist") || strings.Contains(got, "required") {
		t.Errorf("valid tz patch = %q, did not expect validation error", got)
	}
	// Submitting an invalid timezone sets ValidationError instead of EventError.
	if got := send(4, "app--"+addTime, map[string]string{"tz": "Invalid/Zone"}); !strings.Contains(got, "does not exist") {
		t.Errorf("invalid submit patch = %q, want validation error", got)
	}
	addPatch := send(5, "app--"+addTime, map[string]string{"tz": " UTC "})
	if !strings.Contains(addPatch, ">UTC</p>") || !strings.Contains(addPatch, `id="clock-1"`) {
		t.Errorf("add-time patch = %q, want clock-1 UTC clock", addPatch)
	}
	withClock := runtime.NumGoroutine()

	// Verify live ticks actually update the rendered HH:MM:SS timestamp.
	// Diff patches may contain either <time>HH:MM:SS</time> or just the text node.
	timePattern := regexp.MustCompile(`\b\d{2}:\d{2}:\d{2}\b`)
	var initialTime string
	if m := timePattern.FindStringSubmatch(addPatch); m != nil {
		initialTime = m[0]
	}
	var tickChanged bool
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
			if m := timePattern.FindStringSubmatch(p.HTML); m != nil {
				if initialTime == "" {
					initialTime = m[0]
				} else if m[0] != initialTime {
					tickChanged = true
					break
				}
			}
		}
		if tickChanged {
			break
		}
	}
	if !tickChanged {
		t.Errorf("expected clock-1 <time> patch to advance from %q (addPatch=%q)", initialTime, addPatch)
	}

	// Send repeated validation events while clock-1 ticks rapidly under -race.
	for i := range 5 {
		_ = send(10+i, "app--"+validateTZ, map[string]string{"tz": "UTC"})
		time.Sleep(15 * time.Millisecond)
	}

	// Remove clock-1 and verify it disappears and its ticker goroutine stops.
	if got := send(20, "clock-1--"+remove, nil); strings.Contains(got, `id="clock-1"`) {
		t.Errorf("after remove, patch still contained clock-1: %q", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() >= withClock && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := runtime.NumGoroutine(); got >= withClock {
		t.Errorf("expected clock-1 ticker goroutine to stop after remove (before=%d, after=%d)", withClock, got)
	}

	// Adding another clock gets monotonic ID clock-2 (no collision).
	if got := send(21, "app--"+addTime, map[string]string{"tz": "UTC"}); !strings.Contains(got, `id="clock-2"`) {
		t.Errorf("second clock patch = %q, want clock-2", got)
	}
}
