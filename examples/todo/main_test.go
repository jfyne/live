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

var (
	socketIDPattern = regexp.MustCompile(`<body[^>]* live-socket-id="([^"]+)"`)
	taskIDPattern   = regexp.MustCompile(`live-value-id="([^"]+)"`)
)

func TestValidateMessage(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"short", "short", "Length of 10 required, have 5"},
		{"valid", "buy some milk", ""},
		{"utf8 valid", "éééééééééé", ""},
		{"long", strings.Repeat("a", 21), "Your task name is too long > 20, have 21"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := validateMessage(tc.in); got != tc.want {
				t.Errorf("validateMessage(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestTodoFlow(t *testing.T) {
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
	if !strings.Contains(string(body), "Todo list") {
		t.Fatalf("unexpected page body: %s", body)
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

	send := func(id int, typ string, data map[string]any) string {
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

	if got := send(1, validate, map[string]any{"task": "short"}); !strings.Contains(got, "Length of 10 required") {
		t.Errorf("validate patch = %q, want length error", got)
	}
	if got := send(2, save, map[string]any{"task": "short"}); strings.Contains(got, "class=\"task\"") {
		t.Errorf("invalid save should not create task: %q", got)
	}
	saved := send(3, save, map[string]any{"task": "buy some milk"})
	if !strings.Contains(saved, "buy some milk") || !strings.Contains(saved, `class="task"`) {
		t.Fatalf("save patch = %q, want task element", saved)
	}
	idMatch := taskIDPattern.FindStringSubmatch(saved)
	if idMatch == nil {
		t.Fatalf("missing task ID in %q", saved)
	}
	toggled := send(4, done, map[string]any{"id": idMatch[1]})
	if !strings.Contains(toggled, `class="done"`) {
		t.Errorf("done patch = %q, want class=\"done\"", toggled)
	}
}
