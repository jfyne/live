package chat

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

func TestDecodeMessagePayload(t *testing.T) {
	tests := []struct {
		name    string
		in      any
		want    Message
		wantErr bool
	}{
		{
			name: "struct",
			in:   Message{ID: "1", User: "alice", Msg: "hi"},
			want: Message{ID: "1", User: "alice", Msg: "hi"},
		},
		{
			name: "valid map",
			in:   map[string]any{"ID": "2", "User": "bob", "Msg": "hello"},
			want: Message{ID: "2", User: "bob", Msg: "hello"},
		},
		{
			name: "incomplete map",
			in:   map[string]any{"ID": "3"},
			want: Message{ID: "3"},
		},
		{
			name:    "wrong value types in map",
			in:      map[string]any{"ID": 123, "User": true, "Msg": []string{"x"}},
			wantErr: true,
		},
		{
			name:    "unknown type",
			in:      42,
			wantErr: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := live.DecodePayload[Message](tc.in)
			if tc.wantErr {
				if err == nil {
					t.Errorf("DecodePayload(%#v) = %#v, want error", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("DecodePayload(%#v) unexpected error: %v", tc.in, err)
			}
			if got != tc.want {
				t.Errorf("DecodePayload(%#v) = %#v, want %#v", tc.in, got, tc.want)
			}
		})
	}
}

func dialChat(t *testing.T, baseURL string) (*websocket.Conn, string) {
	t.Helper()
	resp, err := http.Get(baseURL)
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
	wsURL := "ws" + strings.TrimPrefix(baseURL, "http") + "?_psid=" + m[1]
	conn, _, err := websocket.Dial(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	conn.SetReadLimit(-1)

	ev := readChatEvent(t, conn)
	if ev.T != live.EventConnect {
		t.Fatalf("first event = %q, want %q", ev.T, live.EventConnect)
	}
	return conn, m[1]
}

func readChatEvent(t *testing.T, conn *websocket.Conn) live.Event {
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

func TestChatBroadcastToSenderAndPeer(t *testing.T) {
	ctx := t.Context()

	h, err := NewHandler()
	if err != nil {
		t.Fatal(err)
	}
	engine := live.NewHttpHandler(ctx, h)
	srv := httptest.NewServer(engine)
	defer srv.Close()

	c1, id1 := dialChat(t, srv.URL)
	c2, id2 := dialChat(t, srv.URL)

	// Wait until both sockets are registered.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, err1 := engine.GetSocket(live.SocketID(id1))
		_, err2 := engine.GetSocket(live.SocketID(id2))
		if err1 == nil && err2 == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Empty message should not produce a patch.
	emptyPayload, _ := json.Marshal(map[string]string{"message": ""})
	emptyMsg, _ := json.Marshal(live.Event{T: send, ID: 1, Data: emptyPayload})
	if err := c1.Write(t.Context(), websocket.MessageText, emptyMsg); err != nil {
		t.Fatal(err)
	}
	for {
		ev := readChatEvent(t, c1)
		if ev.T == live.EventPatch {
			t.Fatalf("empty message emitted unexpected patch: %s", ev.Data)
		}
		if ev.T == live.EventAck && ev.ID == 1 {
			break
		}
	}

	// Send a real message and verify both sender and peer get an Append patch.
	payload, _ := json.Marshal(map[string]string{"message": "hello everyone"})
	msg, _ := json.Marshal(live.Event{T: send, ID: 2, Data: payload})
	if err := c1.Write(t.Context(), websocket.MessageText, msg); err != nil {
		t.Fatal(err)
	}

	waitForAppend := func(label string, conn *websocket.Conn) {
		t.Helper()
		for {
			ev := readChatEvent(t, conn)
			if ev.T != live.EventPatch {
				continue
			}
			var patches []live.Patch
			if err := json.Unmarshal(ev.Data, &patches); err != nil {
				t.Fatal(err)
			}
			for _, p := range patches {
				if p.Action == live.Append && strings.Contains(p.HTML, "hello everyone") {
					return
				}
			}
		}
	}

	waitForAppend("sender", c1)
	waitForAppend("peer", c2)
}
