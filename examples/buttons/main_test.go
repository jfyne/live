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

func TestButtonsGetAndEvents(t *testing.T) {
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
	if !strings.Contains(string(body), ">0</div>") {
		t.Fatalf("expected initial count 0 in %s", body)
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

	steps := []struct {
		event string
		id    int
		want  string
	}{
		{inc, 1, ">1</div>"},
		{dec, 2, ">0</div>"},
		{dec, 3, ">-1</div>"},
	}

	for _, step := range steps {
		data, err := json.Marshal(live.Event{T: step.event, ID: step.id})
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.Write(t.Context(), websocket.MessageText, data); err != nil {
			t.Fatal(err)
		}
		var patchHTML strings.Builder
		for {
			ev := readEvent()
			if ev.T == live.EventPatch {
				var patches []live.Patch
				if err := json.Unmarshal(ev.Data, &patches); err != nil {
					t.Fatal(err)
				}
				for _, p := range patches {
					patchHTML.WriteString(p.HTML)
				}
			}
			if ev.T == live.EventAck && ev.ID == step.id {
				break
			}
		}
		if !strings.Contains(patchHTML.String(), step.want) {
			t.Errorf("after %s: patch HTML %q does not contain %q", step.event, patchHTML.String(), step.want)
		}
	}
}
