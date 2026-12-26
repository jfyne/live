package live

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"
)

// valueServer serves a page that shows a value which changes behind its back.
func valueServer(t *testing.T, value *atomic.Value) string {
	h := NewHandler()
	h.MountHandler = func(ctx context.Context, s *Socket) (any, error) {
		return value.Load(), nil
	}
	h.RenderHandler = func(ctx context.Context, rc *RenderContext) (io.Reader, error) {
		return strings.NewReader(fmt.Sprintf(`<html><body><h1>title</h1><p>%v</p></body></html>`, rc.Assigns)), nil
	}
	h.HandleEvent("noop", func(ctx context.Context, s *Socket, p Params) (any, error) {
		return s.Assigns(), nil
	})
	_, url := newIDTestServer(t, h)
	return url
}

// readPatches returns the patches that come before the answer to an event.
func readPatches(t *testing.T, conn *websocket.Conn) []Patch {
	t.Helper()
	data, _ := json.Marshal(Event{T: "noop", ID: 1})
	if err := conn.Write(t.Context(), websocket.MessageText, data); err != nil {
		t.Fatal(err)
	}
	var out []Patch
	for {
		ev := readEvent(t, conn)
		switch ev.T {
		case EventAck:
			return out
		case EventPatch:
			var patches []Patch
			if err := json.Unmarshal(ev.Data, &patches); err != nil {
				t.Fatal(err)
			}
			out = append(out, patches...)
		}
	}
}

func TestChangeBeforeConnectIsSent(t *testing.T) {
	for _, client := range []string{"url", "cookie"} {
		t.Run(client, func(t *testing.T) {
			var value atomic.Value
			value.Store("old")
			url := valueServer(t, &value)
			page, id := loadPage(t, url)
			value.Store("new")

			query, cookie := "?"+cookieSocketID+"="+id, ""
			if client == "cookie" {
				query, cookie = "", id
			}
			conn, data := connectPage(t, url, query, cookie)
			patches := readPatches(t, conn)
			if len(patches) != 1 || patches[0].Action != Replace || patches[0].HTML != `<p _l_0_1_1="">new</p>` {
				t.Errorf("got patches %v, want only the changed paragraph", patches)
			}
			want := ""
			if client == "url" {
				want = strings.Replace(page, fmt.Sprintf(` live-socket-id="%s"`, id), "", 1)
			}
			if data.Page != want {
				t.Errorf("connect event has page %q, want %q", data.Page, want)
			}
		})
	}
}

func TestNothingSentWithoutChange(t *testing.T) {
	var value atomic.Value
	value.Store("same")
	url := valueServer(t, &value)
	_, id := loadPage(t, url)
	conn, _ := connectPage(t, url, "?"+cookieSocketID+"="+id, "")
	if patches := readPatches(t, conn); len(patches) != 0 {
		t.Errorf("got patches %v, want none", patches)
	}
}

func TestReconnectSendsWholePage(t *testing.T) {
	var value atomic.Value
	value.Store("old")
	url := valueServer(t, &value)
	_, id := loadPage(t, url)
	query := "?" + cookieSocketID + "=" + id
	conn, _ := connectPage(t, url, query, "")
	readPatches(t, conn)
	_ = conn.CloseNow()
	value.Store("new")

	conn, data := connectPage(t, url, query, "")
	if data.Page != "" {
		t.Errorf("server claims to know the page: %q", data.Page)
	}
	patches := readPatches(t, conn)
	if len(patches) != 1 || patches[0].Action != Sync || !strings.Contains(patches[0].HTML, `<p _l_0_1_1="">new</p>`) {
		t.Errorf("got patches %v, want the whole page", patches)
	}
}

// Clients that connect by cookie don't know the Sync action.
func TestReconnectOfOldClientSendsNothingNew(t *testing.T) {
	var value atomic.Value
	value.Store("old")
	conn, _ := connectPage(t, valueServer(t, &value), "", "unknown")
	if patches := readPatches(t, conn); len(patches) != 0 {
		t.Errorf("got patches %v, want none", patches)
	}
}

func TestDuplicateConnectionDoesNotClobberSavedRender(t *testing.T) {
	var value atomic.Value
	value.Store("old")
	h := NewHandler()
	h.MountHandler = func(ctx context.Context, s *Socket) (any, error) {
		return value.Load(), nil
	}
	h.RenderHandler = func(ctx context.Context, rc *RenderContext) (io.Reader, error) {
		return strings.NewReader(fmt.Sprintf(`<html><body><p>%v</p></body></html>`, rc.Assigns)), nil
	}
	e, url := newIDTestServer(t, h)
	_, id := loadPage(t, url)

	// Simulate an active connection already holding id while saved state exists.
	holder := newSocket(e, SocketID(id))
	e.AddSocket(holder)

	_, data := connectPage(t, url, "?"+cookieSocketID+"="+id, "")
	if string(data.ID) == id || data.ID == "" {
		t.Errorf("colliding connection got ID %q, want a new one", data.ID)
	}
	if data.Page != "" {
		t.Errorf("colliding connection got saved page %q, want empty", data.Page)
	}
	state, err := e.socketStateStore.Get(SocketID(id))
	if err != nil {
		t.Fatalf("saved state missing after collision: %v", err)
	}
	if len(state.Render) == 0 {
		t.Error("colliding connection cleared state.Render of the owning ID")
	}
}
