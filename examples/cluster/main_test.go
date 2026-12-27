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

func dialNode(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	m := socketIDPattern.FindStringSubmatch(string(body))
	if m == nil {
		t.Fatalf("missing live-socket-id in %s", body)
	}
	wsURL := "ws" + strings.TrimPrefix(url, "http") + "?_psid=" + m[1]
	conn, _, err := websocket.Dial(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	conn.SetReadLimit(-1)

	ev := readEvent(t, conn)
	if ev.T != live.EventConnect {
		t.Fatalf("first event = %q, want %q", ev.T, live.EventConnect)
	}
	return conn
}

func readEvent(t *testing.T, conn *websocket.Conn) live.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, b, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ev live.Event
	if err := json.Unmarshal(b, &ev); err != nil {
		t.Fatal(err)
	}
	return ev
}

func TestClusterBroadcastAndCleanShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	mux, transport, err := newClusterMux(ctx, "mem://cluster-test-"+live.NewID())
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = transport.Shutdown(context.Background())
	}()

	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Root redirects to /one without following redirects.
	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/one" {
		t.Errorf("GET / = %d Location=%q, want 302 /one", resp.StatusCode, resp.Header.Get("Location"))
	}

	c1 := dialNode(t, srv.URL+"/one")
	c2 := dialNode(t, srv.URL+"/two")

	// Give the mount handlers a moment to register sockets on both nodes.
	time.Sleep(50 * time.Millisecond)

	payload, _ := json.Marshal(map[string]string{"message": "across nodes"})
	msg, _ := json.Marshal(live.Event{T: "send", ID: 1, Data: payload})
	if err := c1.Write(t.Context(), websocket.MessageText, msg); err != nil {
		t.Fatal(err)
	}

	for {
		ev := readEvent(t, c2)
		if ev.T != live.EventPatch {
			continue
		}
		var patches []live.Patch
		if err := json.Unmarshal(ev.Data, &patches); err != nil {
			t.Fatal(err)
		}
		for _, p := range patches {
			if p.Action == live.Append && strings.Contains(p.HTML, "across nodes") {
				return
			}
		}
	}
}
