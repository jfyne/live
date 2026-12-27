package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/jfyne/live"
)

var socketIDPattern = regexp.MustCompile(`<body[^>]* live-socket-id="([^"]+)"`)

func TestClassicHandlerBackwardsCompatibility(t *testing.T) {
	ctx := t.Context()

	var unmounted atomic.Int32
	mux, err := newMux(ctx, func(*live.Socket) {
		unmounted.Add(1)
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/?step=5")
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
	if !strings.Contains(string(body), ">5</strong>") || !strings.Contains(string(body), ">0</strong>") {
		t.Fatalf("unexpected SSR body: %s", body)
	}
	m := socketIDPattern.FindStringSubmatch(string(body))
	if m == nil {
		t.Fatalf("missing live-socket-id in %s", body)
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "?step=5&_psid=" + m[1]
	conn, _, err := websocket.Dial(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetReadLimit(-1)
	t.Cleanup(func() { _ = conn.CloseNow() })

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

	sendAndWait := func(id int, typ string, data map[string]any) string {
		t.Helper()
		payload, _ := json.Marshal(data)
		msg, _ := json.Marshal(live.Event{T: typ, ID: id, Data: payload})
		if err := conn.Write(t.Context(), websocket.MessageText, msg); err != nil {
			t.Fatal(err)
		}
		var html strings.Builder
		for {
			ev := readEvent()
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

	if got := sendAndWait(1, inc, nil); !strings.Contains(got, ">5</strong>") {
		t.Errorf("inc patch = %q, want >5</strong>", got)
	}
	if got := sendAndWait(2, dec, nil); !strings.Contains(got, ">0</strong>") {
		t.Errorf("dec patch = %q, want >0</strong>", got)
	}

	// Self dispatched inside HandleEvent runs asynchronously on the actor without deadlock.
	pingMsg, _ := json.Marshal(live.Event{T: ping, ID: 3})
	if err := conn.Write(t.Context(), websocket.MessageText, pingMsg); err != nil {
		t.Fatal(err)
	}
	gotPong := false
	for !gotPong {
		ev := readEvent()
		if ev.T != live.EventPatch {
			continue
		}
		var patches []live.Patch
		if err := json.Unmarshal(ev.Data, &patches); err != nil {
			t.Fatal(err)
		}
		for _, p := range patches {
			if strings.Contains(p.HTML, "hello from self") {
				gotPong = true
			}
		}
	}

	// EventParams updates step dynamically.
	if got := sendAndWait(4, live.EventParams, map[string]any{"step": 3}); !strings.Contains(got, ">3</strong>") {
		t.Errorf("params patch = %q, want >3</strong>", got)
	}
	if got := sendAndWait(5, inc, nil); !strings.Contains(got, ">3</strong>") {
		t.Errorf("inc after params patch = %q, want >3</strong>", got)
	}

	// Disconnect triggers classic UnmountHandler.
	_ = conn.Close(websocket.StatusNormalClosure, "done")
	deadline := time.Now().Add(2 * time.Second)
	for unmounted.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if unmounted.Load() != 1 {
		t.Errorf("UnmountHandler called %d times, want 1", unmounted.Load())
	}
}
