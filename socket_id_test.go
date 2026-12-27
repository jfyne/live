package live

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

var pageSocketID = regexp.MustCompile(`<body[^>]* live-socket-id="([^"]+)"`)

// loadPage gets a page and returns its HTML and socket ID.
func loadPage(t *testing.T, url string) (string, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	m := pageSocketID.FindStringSubmatch(string(body))
	if m == nil {
		t.Fatalf("no socket ID in page: %s", body)
	}
	return string(body), m[1]
}

// connectPage opens a websocket and returns it with the data of its connect event.
func connectPage(t *testing.T, url, query, cookie string) (*websocket.Conn, connectData) {
	t.Helper()
	opts := &websocket.DialOptions{HTTPHeader: http.Header{}}
	if cookie != "" {
		opts.HTTPHeader.Set("Cookie", cookieSocketID+"="+cookie)
	}
	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(url, "http")+query, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	conn.SetReadLimit(-1)
	ev := readEvent(t, conn)
	if ev.T != EventConnect {
		t.Fatalf("first event is %q, want %q", ev.T, EventConnect)
	}
	var data connectData
	if err := json.Unmarshal(ev.Data, &data); err != nil {
		t.Fatal(err)
	}
	return conn, data
}

func readEvent(t *testing.T, conn *websocket.Conn) Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, b, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ev Event
	if err := json.Unmarshal(b, &ev); err != nil {
		t.Fatal(err)
	}
	return ev
}

func countSockets(e *Engine) int {
	op := engineIterateSockets{resp: make(chan []*Socket, 1)}
	e.iterateSocketsC <- op
	return len(<-op.resp)
}

func newIDTestServer(t *testing.T, h *Handler) (*Engine, string) {
	t.Helper()
	if h.RenderHandler == nil {
		t.Fatal("no render handler")
	}
	ctx, cancel := context.WithCancel(context.Background())
	e := NewHttpHandler(ctx, h)
	server := httptest.NewServer(e)
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
		cancel()
	})
	return e, server.URL
}

func staticHandler() *Handler {
	h := NewHandler()
	h.RenderHandler = func(ctx context.Context, rc *RenderContext) (io.Reader, error) {
		return strings.NewReader(`<html><body><p>page</p></body></html>`), nil
	}
	return h
}

func TestConnectionsHaveOwnSocket(t *testing.T) {
	for _, tt := range []struct {
		name          string
		query, cookie string
	}{
		{"same page twice", "?" + cookieSocketID + "=one", ""},
		{"shared cookie", "", "one"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, url := newIDTestServer(t, staticHandler())
			_, first := connectPage(t, url, tt.query, tt.cookie)
			_, second := connectPage(t, url, tt.query, tt.cookie)
			if first.ID != "one" {
				t.Errorf("first connection has ID %q, want the one it asked for", first.ID)
			}
			if second.ID == first.ID || second.ID == "" {
				t.Errorf("second connection has ID %q, want its own", second.ID)
			}
			if n := countSockets(e); n != 2 {
				t.Errorf("engine has %d sockets, want 2", n)
			}
		})
	}
}

func TestPageIDWinsOverCookie(t *testing.T) {
	e, url := newIDTestServer(t, staticHandler())
	_, id := loadPage(t, url)
	_, got := connectPage(t, url, "?"+cookieSocketID+"="+id, "another-tab")
	if string(got.ID) != id {
		t.Errorf("connected as %q, want %q", got.ID, id)
	}
	if _, err := e.GetSocket(SocketID(id)); err != nil {
		t.Error(err)
	}
}

// The cookie of a page only lives for a second, after which a client sends an
// empty one.
func TestConnectWithoutID(t *testing.T) {
	connected := make(chan bool, 1)
	h := staticHandler()
	h.MountHandler = func(ctx context.Context, s *Socket) (any, error) {
		connected <- s.Connected()
		return nil, nil
	}
	_, url := newIDTestServer(t, h)
	opts := &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": {cookieSocketID + "="}}}
	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(url, "http"), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if !<-connected {
		t.Error("socket of a websocket is not connected")
	}
}

func TestHandlersDoNotSeeSocketID(t *testing.T) {
	type seen struct {
		params Params
		query  string
	}
	for _, tt := range []struct {
		name  string
		query string
		want  string
	}{
		{"plain", "?b=2&" + cookieSocketID + "=one&a=1", "one"},
		{"empty", "?b=2&" + cookieSocketID + "=&a=1", ""},
		{"percent-encoded", "?b=2&%5Fpsid=one&a=1", "one"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := make(chan seen, 1)
			h := staticHandler()
			h.HandleParams(func(ctx context.Context, s *Socket, p Params) (any, error) {
				got <- seen{p, Request(ctx).URL.RawQuery}
				return nil, nil
			})
			_, url := newIDTestServer(t, h)
			_, data := connectPage(t, url, tt.query, "")
			s := <-got
			if want := "b=2&a=1"; s.query != want {
				t.Errorf("query is %q, want %q", s.query, want)
			}
			if want := (Params{"a": "1", "b": "2"}); fmt.Sprint(s.params) != fmt.Sprint(want) {
				t.Errorf("params are %v, want %v", s.params, want)
			}
			if tt.want != "" && string(data.ID) != tt.want {
				t.Errorf("socket ID is %q, want %q", data.ID, tt.want)
			}
		})
	}
}

func TestUploadGoesToOwnSocket(t *testing.T) {
	h := staticHandler()
	h.MountHandler = func(ctx context.Context, s *Socket) (any, error) {
		s.AllowUploads(&UploadConfig{Name: "file", MaxFiles: 1, MaxSize: 1024, Accept: []string{"text/plain; charset=utf-8"}})
		return nil, nil
	}
	e, url := newIDTestServer(t, h)
	conns := map[string]*websocket.Conn{}
	for _, id := range []string{"one", "two"} {
		// Both pages share a cookie naming the first one.
		conns[id], _ = connectPage(t, url, "?"+cookieSocketID+"="+id, "one")
	}

	conn := conns["two"]
	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 1, Field: "file", Name: "a.txt", Size: 5},
	}})
	sendChunk(t, conn, 1, []byte("hello"))
	if r := readReply(t, conn, nil); !r.Done {
		t.Fatalf("reply %+v, want done", r)
	}

	for id, want := range map[string]int{"one": 0, "two": 1} {
		sock, err := e.GetSocket(SocketID(id))
		if err != nil {
			t.Fatal(err)
		}
		if n := len(sock.Uploads()["file"]); n != want {
			t.Errorf("socket %s has %d uploads, want %d", id, n, want)
		}
	}
}

func TestPostIsNotAllowed(t *testing.T) {
	_, url := newIDTestServer(t, staticHandler())
	resp, err := http.Post(url+"?"+cookieSocketID+"=one", "multipart/form-data; boundary=x", strings.NewReader("--x--"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
		t.Errorf("POST status = %d, Allow = %q, want 405 with GET, HEAD", resp.StatusCode, resp.Header.Get("Allow"))
	}
}
