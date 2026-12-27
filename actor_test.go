package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestActorSerializesMutationsAndPreventsLostUpdates(t *testing.T) {
	type state struct {
		Count int
		Items []int
	}

	h := NewHandler()
	h.MountHandler = func(_ context.Context, _ *Socket) (any, error) {
		return &state{}, nil
	}
	h.RenderHandler = func(_ context.Context, rc *RenderContext) (io.Reader, error) {
		st, _ := rc.Assigns.(*state)
		if st == nil {
			return strings.NewReader(`<html><body>nil</body></html>`), nil
		}
		return strings.NewReader(fmt.Sprintf(`<html><body>%d:%d</body></html>`, st.Count, len(st.Items))), nil
	}
	h.HandleEvent("inc", func(_ context.Context, s *Socket, _ Params) (any, error) {
		st := s.Assigns().(*state)
		st.Count++
		st.Items = append(st.Items, st.Count)
		return st, nil
	})
	h.HandleSelf("inc", func(_ context.Context, s *Socket, _ any) (any, error) {
		st := s.Assigns().(*state)
		st.Count++
		st.Items = append(st.Items, st.Count)
		return st, nil
	})

	e, url := newIDTestServer(t, h)
	e.BroadcastLimiter = nil
	conn, data := connectPage(t, url, "?"+cookieSocketID+"=actor-1", "")
	sock, err := e.GetSocket(data.ID)
	if err != nil {
		t.Fatal(err)
	}

	drainCtx, drainCancel := context.WithCancel(t.Context())
	defer drainCancel()
	go drainMessages(drainCtx, conn, 10*time.Second)

	const n = 25
	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		for i := range n {
			b, _ := json.Marshal(Event{T: "inc", ID: i + 1})
			if err := conn.Write(t.Context(), websocket.MessageText, b); err != nil {
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range n {
			if err := sock.Self(t.Context(), "inc", nil); err != nil {
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range n {
			_ = e.Broadcast("inc", nil)
		}
	}()
	go func() {
		defer wg.Done()
		for range n {
			_ = sock.Render(t.Context())
		}
	}()
	wg.Wait()

	want := 3 * n
	waitFor(t, "all actor mutations to finish", func() bool {
		var got int
		_ = sock.do(t.Context(), func(context.Context) {
			if st, ok := sock.Assigns().(*state); ok {
				got = st.Count
			}
		})
		return got == want
	})
}

func TestActorSelfInsideSelfAndConcurrentBroadcastNoDeadlock(t *testing.T) {
	done := make(chan struct{})
	h := NewHandler()
	h.MountHandler = func(_ context.Context, _ *Socket) (any, error) {
		return "init", nil
	}
	h.RenderHandler = func(_ context.Context, rc *RenderContext) (io.Reader, error) {
		return strings.NewReader(fmt.Sprintf(`<html><body>%v</body></html>`, rc.Assigns)), nil
	}
	h.HandleSelf("first", func(ctx context.Context, s *Socket, _ any) (any, error) {
		if err := s.Self(ctx, "second", "chained"); err != nil {
			t.Errorf("nested Self returned error: %v", err)
		}
		return "first", nil
	})
	h.HandleSelf("second", func(_ context.Context, _ *Socket, d any) (any, error) {
		close(done)
		return d, nil
	})
	h.HandleEvent("bcast", func(_ context.Context, s *Socket, p Params) (any, error) {
		old := s.Assigns()
		if err := s.Broadcast("msg", p.String("val")); err != nil {
			return old, err
		}
		// Returning pre-broadcast state must NOT revert the async broadcast.
		return old, nil
	})
	var bcastSeen atomic.Int32
	h.HandleSelf("msg", func(_ context.Context, _ *Socket, d any) (any, error) {
		bcastSeen.Add(1)
		return d, nil
	})

	e, url := newIDTestServer(t, h)
	e.BroadcastLimiter = nil
	c1, d1 := connectPage(t, url, "?"+cookieSocketID+"=b1", "")
	c2, d2 := connectPage(t, url, "?"+cookieSocketID+"=b2", "")
	s1, err := e.GetSocket(d1.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.GetSocket(d2.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Ensure both sockets finished initial mount before triggering chained Self / Broadcast.
	readPatches(t, c1)
	readPatches(t, c2)

	if err := s1.Self(t.Context(), "first", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("nested Self inside HandleSelf deadlocked or did not run")
	}

	// Simultaneous broadcasts from two sockets' HandleEvent must not deadlock.
	var wg sync.WaitGroup
	wg.Add(2)
	sendBcast := func(conn *websocket.Conn, val string) {
		defer wg.Done()
		payload, _ := json.Marshal(map[string]string{"val": val})
		msg, _ := json.Marshal(Event{T: "bcast", ID: 2, Data: payload})
		if err := conn.Write(t.Context(), websocket.MessageText, msg); err != nil {
			t.Errorf("write failed: %v", err)
		}
	}
	go sendBcast(c1, "from-c1")
	go sendBcast(c2, "from-c2")
	wg.Wait()

	waitFor(t, "both broadcast messages delivered to both sockets", func() bool {
		return bcastSeen.Load() == 4
	})
}

func TestActorBroadcastWaitsForMountAndRender(t *testing.T) {
	var order []string
	var orderMu sync.Mutex
	record := func(step string) {
		orderMu.Lock()
		order = append(order, step)
		orderMu.Unlock()
	}

	mountStarted := make(chan struct{})
	releaseMount := make(chan struct{})

	h := NewHandler()
	h.MountHandler = func(_ context.Context, _ *Socket) (any, error) {
		close(mountStarted)
		<-releaseMount
		record("mount")
		return "mounted", nil
	}
	h.RenderHandler = func(_ context.Context, rc *RenderContext) (io.Reader, error) {
		record("render:" + fmt.Sprint(rc.Assigns))
		return strings.NewReader(fmt.Sprintf(`<html><body>%v</body></html>`, rc.Assigns)), nil
	}
	h.HandleSelf("bcast", func(_ context.Context, s *Socket, d any) (any, error) {
		record("bcast:" + fmt.Sprint(s.Assigns()))
		return d, nil
	})

	ctx := t.Context()
	e := NewHttpHandler(ctx, h)
	srv := httptest.NewServer(e)
	defer srv.Close()

	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Cookie": {cookieSocketID + "=order-sock"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()

	<-mountStarted
	if err := e.Broadcast("bcast", "after"); err != nil {
		t.Fatal(err)
	}
	close(releaseMount)

	waitFor(t, "broadcast after mount", func() bool {
		orderMu.Lock()
		defer orderMu.Unlock()
		return len(order) >= 4
	})

	orderMu.Lock()
	defer orderMu.Unlock()
	if order[0] != "mount" || order[1] != "render:mounted" || order[2] != "bcast:mounted" || order[3] != "render:after" {
		t.Errorf("unexpected order: %v", order)
	}
}

func TestHandlerFallbackAndAdditiveUnmount(t *testing.T) {
	ctx := t.Context()

	var events []string
	var mu sync.Mutex
	add := func(s string) {
		mu.Lock()
		events = append(events, s)
		mu.Unlock()
	}

	h := staticHandler()
	h.HandleEvent("exact", func(_ context.Context, _ *Socket, _ Params) (any, error) {
		add("exact-event")
		return nil, nil
	})
	h.HandleFallbackEvent(func(_ context.Context, _ *Socket, ev string, _ Params) (any, error) {
		add("fb-event:" + ev)
		return nil, nil
	})
	h.HandleSelf("exact", func(_ context.Context, _ *Socket, _ any) (any, error) {
		add("exact-self")
		return nil, nil
	})
	h.HandleFallbackSelf(func(_ context.Context, _ *Socket, ev string, _ any) (any, error) {
		add("fb-self:" + ev)
		return nil, nil
	})
	h.HandleUnmount(func(*Socket) error {
		add("hook-unmount-1")
		return errors.New("unmount err logged")
	})
	h.HandleUnmount(nil) // ignored cleanly
	h.HandleUnmount(func(*Socket) error {
		add("hook-unmount-2")
		return nil
	})
	// Overwriting UnmountHandler afterward must NOT drop HandleUnmount hooks.
	h.UnmountHandler = func(*Socket) error {
		add("field-unmount")
		return nil
	}

	e := NewHttpHandler(ctx, h)
	s := NewSocket(ctx, e, "fb-sock")
	e.AddSocket(s)

	if err := e.CallEvent(ctx, "exact", s, Event{}); err != nil {
		t.Fatal(err)
	}
	if err := e.CallEvent(ctx, "other", s, Event{}); err != nil {
		t.Fatal(err)
	}
	if err := e.handleSelf(ctx, "exact", s, Event{}); err != nil {
		t.Fatal(err)
	}
	if err := e.handleSelf(ctx, "other", s, Event{}); err != nil {
		t.Fatal(err)
	}
	e.DeleteSocket(s)

	want := []string{"exact-event", "fb-event:other", "exact-self", "fb-self:other", "field-unmount", "hook-unmount-1", "hook-unmount-2"}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(events, ",") != strings.Join(want, ",") {
		t.Errorf("events = %v, want %v", events, want)
	}
}

func TestActorQueuesWorkBeforeStartActorAndUnblocksOnStop(t *testing.T) {
	queueLen := func(s *Socket) int {
		s.mailbox.mu.Lock()
		defer s.mailbox.mu.Unlock()
		return len(s.mailbox.queue)
	}

	t.Run("queues broadcast self and render behind mount before startActor", func(t *testing.T) {
		var order []string
		var orderMu sync.Mutex
		record := func(step string) {
			orderMu.Lock()
			order = append(order, step)
			orderMu.Unlock()
		}

		h := NewHandler()
		h.RenderHandler = func(_ context.Context, rc *RenderContext) (io.Reader, error) {
			record("render:" + fmt.Sprint(rc.Assigns))
			return strings.NewReader(fmt.Sprintf(`<html><body>%v</body></html>`, rc.Assigns)), nil
		}
		h.HandleSelf("bcast", func(_ context.Context, _ *Socket, _ any) (any, error) {
			record("bcast")
			return "after-bcast", nil
		})
		h.HandleSelf("self", func(_ context.Context, _ *Socket, _ any) (any, error) {
			record("self")
			return "after-self", nil
		})

		e := NewHttpHandler(t.Context(), h)
		e.BroadcastLimiter = nil

		sock := newSocket(e, "prestart")
		sock.useActor.Store(true)
		sock.mailbox.enqueue(func(aCtx context.Context) {
			record("mount")
			sock.Assign("mounted")
			if err := sock.renderDirect(aCtx); err != nil {
				t.Errorf("mount renderDirect failed: %v", err)
			}
		})
		e.AddSocket(sock)

		if err := e.Broadcast("bcast", nil); err != nil {
			t.Fatal(err)
		}

		selfErr := make(chan error, 1)
		go func() {
			selfErr <- sock.Self(t.Context(), "self", nil)
		}()
		waitFor(t, "self queued behind mount and broadcast", func() bool {
			return queueLen(sock) == 3
		})

		renderErr := make(chan error, 1)
		go func() {
			renderErr <- sock.Render(t.Context())
		}()
		waitFor(t, "render queued behind mount, broadcast, and self", func() bool {
			return queueLen(sock) == 4
		})

		orderMu.Lock()
		ranEarly := len(order)
		orderMu.Unlock()
		if ranEarly != 0 {
			t.Fatalf("expected no handlers to run before startActor, got %v", order)
		}

		sock.startActor(t.Context())

		if err := <-selfErr; err != nil {
			t.Fatalf("Self returned error: %v", err)
		}
		if err := <-renderErr; err != nil {
			t.Fatalf("Render returned error: %v", err)
		}
		e.DeleteSocket(sock)

		want := []string{"mount", "render:mounted", "bcast", "render:after-bcast", "self", "render:after-self", "render:after-self"}
		orderMu.Lock()
		defer orderMu.Unlock()
		if strings.Join(order, ",") != strings.Join(want, ",") {
			t.Errorf("order = %v, want %v", order, want)
		}
	})

	t.Run("stopActor before startActor unblocks waiting Self with ErrNoSocket", func(t *testing.T) {
		h := staticHandler()
		h.HandleSelf("self", func(_ context.Context, _ *Socket, _ any) (any, error) {
			t.Error("self handler ran after stopActor")
			return nil, nil
		})
		e := NewHttpHandler(t.Context(), h)

		sock := newSocket(e, "aborted")
		sock.useActor.Store(true)
		sock.mailbox.enqueue(func(context.Context) {
			t.Error("mount task ran after stopActor")
		})
		e.AddSocket(sock)

		selfErr := make(chan error, 1)
		go func() {
			selfErr <- sock.Self(t.Context(), "self", nil)
		}()
		waitFor(t, "self queued behind mount", func() bool {
			return queueLen(sock) == 2
		})

		e.DeleteSocket(sock)

		select {
		case err := <-selfErr:
			if !errors.Is(err, ErrNoSocket) {
				t.Fatalf("Self err = %v, want ErrNoSocket", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Self blocked after stopActor before startActor")
		}

		sock.startActor(t.Context())
		if sock.actorStarted.Load() {
			t.Fatal("startActor started a stopped socket actor")
		}
	})
}
