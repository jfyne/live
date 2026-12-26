package live

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

// reconnectHandler shows what is assigned. Its unmounts report on unmounting
// and then wait for release.
func reconnectHandler() (h *Handler, unmounting chan *Socket, release chan struct{}) {
	unmounting, release = make(chan *Socket, 2), make(chan struct{})
	h = NewHandler()
	h.MountHandler = func(ctx context.Context, s *Socket) (any, error) {
		return "mounted", nil
	}
	h.UnmountHandler = func(s *Socket) error {
		unmounting <- s
		<-release
		return nil
	}
	h.RenderHandler = func(ctx context.Context, rc *RenderContext) (io.Reader, error) {
		return strings.NewReader(fmt.Sprintf(`<html><body><p>%v</p></body></html>`, rc.Assigns)), nil
	}
	h.HandleEvent("noop", func(ctx context.Context, s *Socket, p Params) (any, error) {
		return s.Assigns(), nil
	})
	return h, unmounting, release
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func TestReconnectDuringUnmountKeepsState(t *testing.T) {
	h, unmounting, release := reconnectHandler()
	e, url := newIDTestServer(t, h)
	query := "?" + cookieSocketID + "=one"

	conn, _ := connectPage(t, url, query, "")
	readPatches(t, conn)
	_ = conn.CloseNow()
	old := <-unmounting
	if got := old.Assigns(); got != "mounted" {
		t.Errorf("unmount handler sees %v assigned, want mounted", got)
	}

	conn, data := connectPage(t, url, query, "")
	readPatches(t, conn)
	close(release)
	waitFor(t, "the old socket to be gone", func() bool { return old.Assigns() == nil })

	sock, err := e.GetSocket(data.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := sock.Assigns(); got != "mounted" {
		t.Errorf("new connection has %v assigned, want mounted", got)
	}
}

// A handler may still be busy with an event when its connection ends.
func TestDeletedSocketDoesNotTouchState(t *testing.T) {
	h, unmounting, release := reconnectHandler()
	close(release)
	e, url := newIDTestServer(t, h)
	query := "?" + cookieSocketID + "=one"

	conn, _ := connectPage(t, url, query, "")
	readPatches(t, conn)
	_ = conn.CloseNow()
	old := <-unmounting
	waitFor(t, "the old socket to be gone", func() bool { return old.Assigns() == nil })

	// Its ID is free again at some point after that.
	var id SocketID
	waitFor(t, "the ID to be free", func() bool {
		conn, data := connectPage(t, url, query, "")
		readPatches(t, conn)
		id = data.ID
		if id != "one" {
			_ = conn.CloseNow()
			<-unmounting
		}
		return id == "one"
	})
	old.Assign("stale")
	sock, err := e.GetSocket(id)
	if err != nil {
		t.Fatal(err)
	}
	if got := sock.Assigns(); got != "mounted" {
		t.Errorf("new connection has %v assigned, want mounted", got)
	}
	if got := old.Assigns(); got != nil {
		t.Errorf("deleted socket has %v assigned, want nothing", got)
	}
}
