package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/jfyne/live"
)

func TestObserverAndPlaygroundIntegration(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var srvURL string
	handler, _, playEngine, _, _, err := newApp(ctx, func() string { return srvURL })
	if err != nil {
		t.Fatalf("newApp: %v", err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	srvURL = srv.URL

	for _, path := range []string{"/", "/playground", "/live.js"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d", path, resp.StatusCode)
		}
	}

	// Connect to /playground and emit an event.
	pWS, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/playground", nil)
	if err != nil {
		t.Fatalf("dial playground: %v", err)
	}
	defer pWS.Close(websocket.StatusNormalClosure, "")
	waitForEvent(t, ctx, pWS, live.EventConnect)

	evBytes, err := json.Marshal(live.Event{T: "inc", ID: 1})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := pWS.Write(ctx, websocket.MessageText, evBytes); err != nil {
		t.Fatalf("write inc: %v", err)
	}
	waitForEvent(t, ctx, pWS, live.EventAck)

	// Confirm the playground engine snapshot sees the connected socket and handled event.
	snap := playEngine.Snapshot()
	if snap.ActiveSockets != 1 || snap.TotalEvents != 1 {
		t.Fatalf("unexpected playground snapshot: %+v", snap)
	}

	// Confirm the observer Sockets tab renders that socket ID over HTTP GET.
	resp, err := http.Get(srv.URL + "/?tab=sockets")
	if err != nil {
		t.Fatalf("GET /?tab=sockets: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), string(snap.Sockets[0].ID)) {
		t.Fatalf("expected observer sockets tab to include playground socket ID %s", snap.Sockets[0].ID)
	}
}

func waitForEvent(t *testing.T, ctx context.Context, conn *websocket.Conn, want string) {
	t.Helper()
	rCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for {
		_, data, err := conn.Read(rCtx)
		if err != nil {
			t.Fatalf("read waiting for %q: %v", want, err)
		}
		var ev live.Event
		if err := json.Unmarshal(data, &ev); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if ev.T == want {
			return
		}
	}
}
