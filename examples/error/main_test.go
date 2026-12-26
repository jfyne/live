package main

import (
	"context"
	"encoding/json"
	"errors"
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

func TestErrorExampleEventAndMountError(t *testing.T) {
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

	payload, err := json.Marshal(map[string]string{"msg": "I'm a problem"})
	if err != nil {
		t.Fatal(err)
	}
	msg, err := json.Marshal(live.Event{T: problem, ID: 1, Data: payload})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(t.Context(), websocket.MessageText, msg); err != nil {
		t.Fatal(err)
	}

	gotErr := ""
	for {
		ev := readEvent()
		if ev.T == live.EventError {
			var ee live.ErrorEvent
			if err := json.Unmarshal(ev.Data, &ee); err != nil {
				t.Fatal(err)
			}
			gotErr = ee.Err
		}
		if ev.T == live.EventAck && ev.ID == 1 {
			break
		}
	}
	if !strings.Contains(gotErr, "I'm a problem") {
		t.Errorf("error event = %q, want substring %q", gotErr, "I'm a problem")
	}

	// Verify ErrorHandler returns HTTP 400 on mount failure.
	h, err := newHandler()
	if err != nil {
		t.Fatal(err)
	}
	h.MountHandler = func(ctx context.Context, s *live.Socket) (any, error) {
		return nil, errors.New("mount failure")
	}
	errSrv := httptest.NewServer(live.NewHttpHandler(ctx, h))
	defer errSrv.Close()

	errResp, err := http.Get(errSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	errBody, _ := io.ReadAll(errResp.Body)
	errResp.Body.Close()
	if errResp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", errResp.StatusCode)
	}
	if !strings.Contains(string(errBody), "mount failure") {
		t.Errorf("body = %q, want substring %q", errBody, "mount failure")
	}
}
