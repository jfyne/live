package live

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// reconnectHandler shows what is assigned. Its unmounts report on unmounting
// and then wait for release.
func reconnectHandler() (h *Handler, unmounting chan *Socket, release chan struct{}) {
	unmounting, release = make(chan *Socket, 8), make(chan struct{})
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
	var releaseOnce sync.Once
	doRelease := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(doRelease)
	query := "?" + cookieSocketID + "=one"

	conn, _ := connectPage(t, url, query, "")
	readPatches(t, conn)
	_ = conn.CloseNow()
	old := <-unmounting
	if got := old.Assigns(); got != "mounted" {
		t.Errorf("unmount handler sees %v assigned, want mounted", got)
	}
	if _, err := e.GetSocket("one"); !errors.Is(err, ErrNoSocket) {
		t.Errorf("GetSocket during unmount returned err %v, want %v", err, ErrNoSocket)
	}

	conn, data := connectPage(t, url, query, "")
	if data.ID == "one" || data.ID == "" {
		t.Errorf("reconnecting client got ID %q, want a new one", data.ID)
	}
	readPatches(t, conn)
	doRelease()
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

func TestDuplicateDeleteDoesNotAffectNewSocket(t *testing.T) {
	h, unmounting, release := reconnectHandler()
	close(release)
	e, url := newIDTestServer(t, h)
	query := "?" + cookieSocketID + "=one"

	conn, _ := connectPage(t, url, query, "")
	readPatches(t, conn)
	_ = conn.CloseNow()
	old := <-unmounting
	waitFor(t, "the old socket to be gone", func() bool { return old.Assigns() == nil })

	waitFor(t, "the ID to be free", func() bool {
		conn, data := connectPage(t, url, query, "")
		readPatches(t, conn)
		if data.ID != "one" {
			_ = conn.CloseNow()
			<-unmounting
		}
		return data.ID == "one"
	})
	sock, err := e.GetSocket("one")
	if err != nil {
		t.Fatal(err)
	}

	e.DeleteSocket(old)
	<-unmounting

	got, err := e.GetSocket("one")
	if err != nil {
		t.Fatalf("GetSocket after duplicate DeleteSocket failed: %v", err)
	}
	if got != sock {
		t.Errorf("GetSocket returned %p, want new socket %p", got, sock)
	}
	if assigns := sock.Assigns(); assigns != "mounted" {
		t.Errorf("new connection has %v assigned, want mounted", assigns)
	}
}

func TestOverlappingDeletesKeepIDReserved(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	unmounting := make(chan chan struct{}, 2)
	h := NewHandler()
	h.UnmountHandler = func(s *Socket) error {
		done := make(chan struct{})
		unmounting <- done
		<-done
		return nil
	}
	e := NewHttpHandler(ctx, h)

	s1 := newSocket(e, "one")
	e.AddSocket(s1)
	s1.Assign("first")

	finished := make(chan struct{}, 2)
	go func() {
		e.DeleteSocket(s1)
		finished <- struct{}{}
	}()
	done1 := <-unmounting
	var once1, once2 sync.Once
	close1 := func() { once1.Do(func() { close(done1) }) }
	waited := 0
	var done2 chan struct{}
	close2 := func() {
		if done2 != nil {
			once2.Do(func() { close(done2) })
		}
	}
	expected := 1
	t.Cleanup(func() {
		close1()
		close2()
		for ; waited < expected; waited++ {
			<-finished
		}
	})

	s2 := newSocket(e, "one")
	e.AddSocket(s2)
	s2.Assign("second")
	expected = 2
	go func() {
		e.DeleteSocket(s2)
		finished <- struct{}{}
	}()
	done2 = <-unmounting

	close1()
	<-finished
	waited++
	if e.addSocket(newSocket(e, "one"), true) {
		t.Error("ID was freed while an overlapping DeleteSocket was still unmounting")
	}

	close2()
	<-finished
	waited++
	if !e.addSocket(newSocket(e, "one"), true) {
		t.Error("ID stayed reserved after all overlapping DeleteSocket calls completed")
	}
}

func TestDeletedSocketSaveAndRestoreRenderAreNoOps(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	e := NewHttpHandler(ctx, NewHandler())
	old := newSocket(e, "one")
	e.AddSocket(old)
	old.Assign("old")
	e.DeleteSocket(old)

	fresh := newSocket(e, "one")
	fresh.Assign("fresh")
	wantPage := "<html><body><p>fresh</p></body></html>"
	fresh.saveRender([]byte(wantPage))

	old.saveRender([]byte("<html><body><p>stale</p></body></html>"))
	if got := old.restoreRender(); got != nil {
		t.Errorf("deleted socket restoreRender returned %q, want nil", got)
	}
	if got := string(fresh.restoreRender()); got != wantPage {
		t.Errorf("fresh socket restoreRender returned %q, want %q", got, wantPage)
	}
	if got := fresh.Assigns(); got != "fresh" {
		t.Errorf("fresh socket has %v assigned, want fresh", got)
	}
}

func TestDeletedSocketSelfDoesNotRunOnReusedID(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	called := make(chan struct{}, 1)
	h := NewHandler()
	h.HandleSelf("ping", func(ctx context.Context, s *Socket, data any) (any, error) {
		called <- struct{}{}
		return s.Assigns(), nil
	})
	e := NewHttpHandler(ctx, h)

	old := NewSocket(ctx, e, "one")
	e.AddSocket(old)
	e.DeleteSocket(old)

	fresh := newSocket(e, "one")
	e.AddSocket(fresh)

	if err := old.Self(ctx, "ping", nil); !errors.Is(err, ErrNoSocket) {
		t.Errorf("old.Self err = %v, want ErrNoSocket", err)
	}
	select {
	case <-called:
		t.Error("SelfHandler ran on deleted socket whose ID was reused")
	default:
	}
}
