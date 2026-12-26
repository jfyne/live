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

func TestValidateName(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"short", "abc", "short name (3)"},
		{"boundary short", "abcde", "short name (5)"},
		{"valid", "abcdef", ""},
		{"utf8 runes valid", "hélloé", ""},
		{"long", "abcdefghijk", "long name (11)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := validateName(tc.in); got != tc.want {
				t.Errorf("validateName(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestPrefillGetValidateAndSave(t *testing.T) {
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
	if !strings.Contains(string(body), "Test User") || !strings.Contains(string(body), "35") {
		t.Fatalf("expected prefilled defaults in %s", body)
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

	if got := send(1, validate, map[string]any{"name": "hi"}); !strings.Contains(got, "short name (2)") {
		t.Errorf("validate patch = %q, want short name (2)", got)
	}
	if got := send(2, save, map[string]any{"name": "x", "age": "22"}); !strings.Contains(got, "short name (1)") || strings.Contains(got, "x, 22") {
		t.Errorf("invalid save should not overwrite state: %q", got)
	}
	if got := send(3, save, map[string]any{"name": "Alice1", "age": "42"}); !strings.Contains(got, "Alice1, 42") {
		t.Errorf("valid save patch = %q, want Alice1, 42", got)
	}
}
