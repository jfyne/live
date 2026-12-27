package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/jfyne/live"
)

var socketIDPattern = regexp.MustCompile(`<body[^>]* live-socket-id="([^"]+)"`)

func TestAlpineSuggestSelectAndSubmit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mux, err := newMux(ctx)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(mux)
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
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(body), `id="search-input"`) {
		t.Fatalf("expected fixed search-input id in %s", body)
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

	send := func(id int, typ string, data map[string]string) string {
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

	if got := send(1, suggest, map[string]string{"search": "two"}); !strings.Contains(got, "Item Two") || strings.Contains(got, "Item Three") {
		t.Errorf("suggest by name = %q, want only Item Two", got)
	}
	if got := send(2, suggest, map[string]string{"search": "4"}); !strings.Contains(got, "Item Four") || strings.Contains(got, "Item Two") {
		t.Errorf("suggest by ID = %q, want only Item Four", got)
	}
	if got := send(3, selected, map[string]string{"id": "4"}); !strings.Contains(got, `id="selected-item-0"`) {
		t.Errorf("selected patch = %q, want selected-item-0", got)
	}
	// Selecting the same ID again must not duplicate it.
	if got := send(4, selected, map[string]string{"id": "4"}); got != "" {
		t.Errorf("duplicate select emitted unexpected patch: %q", got)
	}
	if got := send(5, submit, nil); got != "" {
		t.Errorf("submit emitted unexpected patch: %q", got)
	}
}
