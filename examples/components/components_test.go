package components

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
	cs, err := NewClockState("UTC")
	if err != nil {
		t.Fatalf("unexpected error for UTC: %v", err)
	}
	later := time.Unix(100, 0).UTC()
	updated := cs.Update(later)
	if updated == cs {
		t.Error("Update should return a new ClockState snapshot")
	}
	if updated.FormattedTime() != "00:01:40" {
		t.Errorf("FormattedTime() = %q, want 00:01:40", updated.FormattedTime())
	}
}

func TestPageComponentValidateAndAddClock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h := live.NewHandler(
		page.WithComponentMount(func(ctx context.Context, h *live.Handler, s *live.Socket) (*page.Component, error) {
			return NewPage("app", h, s, "Clocks")
		}),
		page.WithComponentRenderer(),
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

	if got := send(1, "app--"+validateTZ, map[string]string{"tz": "Invalid/Zone"}); !strings.Contains(got, "does not exist") {
		t.Errorf("invalid tz patch = %q, want validation error", got)
	}
	if got := send(2, "app--"+validateTZ, map[string]string{"tz": " UTC "}); strings.Contains(got, "does not exist") {
		t.Errorf("valid tz patch = %q, did not expect validation error", got)
	}
	if got := send(3, "app--"+addTime, map[string]string{"tz": " UTC "}); !strings.Contains(got, ">UTC</p>") {
		t.Errorf("add-time patch = %q, want UTC clock", got)
	}
}
