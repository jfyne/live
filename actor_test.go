package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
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
		sock.mailbox.tryEnqueue(func(aCtx context.Context) {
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
		sock.mailbox.tryEnqueue(func(context.Context) {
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

func TestActorReviewRegressions(t *testing.T) {
	t.Run("curGoroutineID returns non-zero", func(t *testing.T) {
		if gid := curGoroutineID(); gid == 0 {
			t.Fatal("curGoroutineID() = 0, want non-zero")
		}
	})

	t.Run("Self and Render with context.Background inside handler do not deadlock", func(t *testing.T) {
		selfRan := make(chan struct{}, 1)
		var unmounts atomic.Int32
		h := staticHandler()
		h.HandleEvent("trigger", func(_ context.Context, s *Socket, _ Params) (any, error) {
			if err := s.Self(context.Background(), "bgself", nil); err != nil {
				t.Errorf("Self(context.Background()) failed: %v", err)
			}
			return s.Assigns(), nil
		})
		h.HandleSelf("bgself", func(_ context.Context, s *Socket, _ any) (any, error) {
			if err := s.Render(context.Background()); err != nil {
				t.Errorf("Render(context.Background()) failed: %v", err)
			}
			select {
			case selfRan <- struct{}{}:
			default:
			}
			return s.Assigns(), nil
		})
		h.HandleUnmount(func(*Socket) error {
			unmounts.Add(1)
			return nil
		})

		_, url := newIDTestServer(t, h)
		conn, _ := connectPage(t, url, "", "")
		readPatches(t, conn)

		msg, _ := json.Marshal(Event{T: "trigger", ID: 1})
		if err := conn.Write(t.Context(), websocket.MessageText, msg); err != nil {
			t.Fatal(err)
		}
		waitForAck(t, conn, 1)
		select {
		case <-selfRan:
		case <-time.After(2 * time.Second):
			t.Fatal("bgself did not run")
		}
		_ = conn.Close(websocket.StatusNormalClosure, "bye")
		waitFor(t, "unmount after close", func() bool {
			return unmounts.Load() == 1
		})
	})

	t.Run("panics in mount event and broadcast only drop affected socket", func(t *testing.T) {
		h := staticHandler()
		h.MountHandler = func(_ context.Context, s *Socket) (any, error) {
			if s.Connected() && s.ID() == "panic-mount" {
				panic("mount boom")
			}
			return "ok", nil
		}
		h.HandleEvent("boom", func(context.Context, *Socket, Params) (any, error) {
			panic("event boom")
		})
		h.HandleSelf("boom", func(_ context.Context, s *Socket, _ any) (any, error) {
			if s.ID() == "panic-bcast" {
				panic("bcast boom")
			}
			return "survived", nil
		})

		e, url := newIDTestServer(t, h)
		e.BroadcastLimiter = nil

		badMount, _ := connectPage(t, url, "?"+cookieSocketID+"=panic-mount", "")
		requireWSClosed(t, badMount, 2*time.Second)

		badEvent, _ := connectPage(t, url, "?"+cookieSocketID+"=panic-event", "")
		readPatches(t, badEvent)
		msg, _ := json.Marshal(Event{T: "boom", ID: 1})
		if err := badEvent.Write(t.Context(), websocket.MessageText, msg); err != nil {
			t.Fatal(err)
		}
		requireWSClosed(t, badEvent, 2*time.Second)

		badBcast, _ := connectPage(t, url, "?"+cookieSocketID+"=panic-bcast", "")
		good, goodData := connectPage(t, url, "?"+cookieSocketID+"=good-sock", "")
		readPatches(t, badBcast)
		readPatches(t, good)
		if err := e.Broadcast("boom", nil); err != nil {
			t.Fatal(err)
		}
		goodSock, err := e.GetSocket(goodData.ID)
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, "good socket survived broadcast panic", func() bool {
			return goodSock.Assigns() == "survived"
		})
		requireWSClosed(t, badBcast, 2*time.Second)
		waitFor(t, "bad broadcast socket dropped", func() bool {
			_, err := e.GetSocket("panic-bcast")
			return errors.Is(err, ErrNoSocket)
		})
	})

	t.Run("cross-socket Self does not deadlock", func(t *testing.T) {
		var peersMu sync.Mutex
		peers := map[SocketID]*Socket{}
		var seen atomic.Int32
		var unmounts atomic.Int32
		entered := make(chan struct{}, 2)
		release := make(chan struct{})

		h := staticHandler()
		h.HandleEvent("ping-peer", func(ctx context.Context, s *Socket, p Params) (any, error) {
			entered <- struct{}{}
			<-release
			peersMu.Lock()
			peer := peers[SocketID(p.String("peer"))]
			peersMu.Unlock()
			if peer == nil {
				return nil, errors.New("missing peer")
			}
			callCtx := ctx
			if p.String("bg") == "1" {
				callCtx = context.Background()
			}
			if err := peer.Self(callCtx, "from-peer", nil); err != nil {
				return nil, err
			}
			return s.Assigns(), nil
		})
		h.HandleSelf("from-peer", func(_ context.Context, s *Socket, _ any) (any, error) {
			seen.Add(1)
			return s.Assigns(), nil
		})
		h.HandleUnmount(func(*Socket) error {
			unmounts.Add(1)
			return nil
		})

		e, url := newIDTestServer(t, h)
		c1, d1 := connectPage(t, url, "?"+cookieSocketID+"=peer-a", "")
		c2, d2 := connectPage(t, url, "?"+cookieSocketID+"=peer-b", "")
		readPatches(t, c1)
		readPatches(t, c2)
		s1, err := e.GetSocket(d1.ID)
		if err != nil {
			t.Fatal(err)
		}
		s2, err := e.GetSocket(d2.ID)
		if err != nil {
			t.Fatal(err)
		}
		peersMu.Lock()
		peers[d1.ID] = s1
		peers[d2.ID] = s2
		peersMu.Unlock()

		sendPing := func(conn *websocket.Conn, peer SocketID, bg string) {
			payload, _ := json.Marshal(map[string]string{"peer": string(peer), "bg": bg})
			msg, _ := json.Marshal(Event{T: "ping-peer", ID: 1, Data: payload})
			if err := conn.Write(t.Context(), websocket.MessageText, msg); err != nil {
				t.Errorf("write failed: %v", err)
			}
		}
		sendPing(c1, d2.ID, "0")
		sendPing(c2, d1.ID, "1")
		<-entered
		<-entered
		close(release)

		waitForAck(t, c1, 1)
		waitForAck(t, c2, 1)
		waitFor(t, "both peers received Self", func() bool {
			return seen.Load() == 2
		})
		_ = c1.Close(websocket.StatusNormalClosure, "bye")
		_ = c2.Close(websocket.StatusNormalClosure, "bye")
		waitFor(t, "both peers unmounted", func() bool {
			return unmounts.Load() == 2
		})
	})

	t.Run("DeleteSocket from own handler returns without deadlock", func(t *testing.T) {
		var e *Engine
		deleted := make(chan struct{})
		var unmounted atomic.Bool

		h := staticHandler()
		h.HandleEvent("kick-self", func(_ context.Context, s *Socket, _ Params) (any, error) {
			e.DeleteSocket(s)
			close(deleted)
			return nil, nil
		})
		h.HandleUnmount(func(*Socket) error {
			unmounted.Store(true)
			return nil
		})

		var url string
		e, url = newIDTestServer(t, h)
		conn, _ := connectPage(t, url, "", "")
		readPatches(t, conn)

		msg, _ := json.Marshal(Event{T: "kick-self", ID: 1})
		if err := conn.Write(t.Context(), websocket.MessageText, msg); err != nil {
			t.Fatal(err)
		}
		select {
		case <-deleted:
		case <-time.After(2 * time.Second):
			t.Fatal("DeleteSocket from own handler deadlocked")
		}
		waitFor(t, "self-deleted socket unmounted", unmounted.Load)
	})

	t.Run("external DeleteSocket closes serveWS cleanly on next event", func(t *testing.T) {
		h := staticHandler()
		h.HandleEvent("noop", func(_ context.Context, s *Socket, _ Params) (any, error) {
			return s.Assigns(), nil
		})
		e, url := newIDTestServer(t, h)
		conn, data := connectPage(t, url, "", "")
		readPatches(t, conn)
		sock, err := e.GetSocket(data.ID)
		if err != nil {
			t.Fatal(err)
		}
		e.DeleteSocket(sock)

		msg, _ := json.Marshal(Event{T: "noop", ID: 1})
		_ = conn.Write(t.Context(), websocket.MessageText, msg)
		requireWSClosed(t, conn, 2*time.Second)
	})

	t.Run("mailbox overflow cancels actor and triggers closeSlow", func(t *testing.T) {
		h := staticHandler()
		e := NewHttpHandler(t.Context(), h)
		sock := NewSocket(t.Context(), e, "overflow")
		defer e.DeleteSocket(sock)

		closedSlow := make(chan struct{}, 1)
		sock.closeSlow = func() {
			select {
			case closedSlow <- struct{}{}:
			default:
			}
		}
		sock.mailbox.mu.Lock()
		sock.mailbox.limit = 4
		sock.mailbox.mu.Unlock()

		block := make(chan struct{})
		started := make(chan struct{})
		if !sock.enqueueOrOverflow(func(context.Context) {
			close(started)
			<-block
		}) {
			t.Fatal("initial task rejected")
		}
		<-started

		overflowed := false
		for range 10 {
			if !sock.enqueueOrOverflow(func(context.Context) {}) {
				overflowed = true
				break
			}
		}
		if !overflowed {
			t.Fatal("expected mailbox overflow")
		}
		select {
		case <-closedSlow:
		case <-time.After(2 * time.Second):
			t.Fatal("closeSlow not triggered on mailbox overflow")
		}
		close(block)
		select {
		case <-sock.done:
		case <-time.After(2 * time.Second):
			t.Fatal("actor did not stop after mailbox overflow")
		}
	})

	t.Run("rapid cancellation after connect keeps mounts equal to unmounts", func(t *testing.T) {
		var mounts, unmounts atomic.Int64
		h := staticHandler()
		h.MountHandler = func(_ context.Context, s *Socket) (any, error) {
			if s.Connected() {
				mounts.Add(1)
			}
			return "ok", nil
		}
		h.HandleUnmount(func(*Socket) error {
			unmounts.Add(1)
			return nil
		})
		e := NewHttpHandler(t.Context(), h)

		var serveWG sync.WaitGroup
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			serveWG.Add(1)
			defer serveWG.Done()
			e.ServeHTTP(w, r)
		}))
		defer srv.Close()

		wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
		for range 40 {
			conn, _, err := websocket.Dial(t.Context(), wsURL, nil)
			if err != nil {
				continue
			}
			_ = conn.CloseNow()
		}
		serveWG.Wait()
		if mounts.Load() != unmounts.Load() {
			t.Fatalf("mounts = %d, unmounts = %d; want equal", mounts.Load(), unmounts.Load())
		}
	})

	t.Run("disconnect drains already-received events without cancelling handler ctx", func(t *testing.T) {
		var handled, canceled atomic.Int32
		var unmounted atomic.Bool
		h := staticHandler()
		h.HandleEvent("work", func(ctx context.Context, s *Socket, _ Params) (any, error) {
			time.Sleep(20 * time.Millisecond)
			if ctx.Err() != nil {
				canceled.Add(1)
			}
			handled.Add(1)
			return s.Assigns(), nil
		})
		h.HandleUnmount(func(*Socket) error {
			unmounted.Store(true)
			return nil
		})

		_, url := newIDTestServer(t, h)
		conn, _ := connectPage(t, url, "", "")
		readPatches(t, conn)
		for i := range 5 {
			msg, _ := json.Marshal(Event{T: "work", ID: i + 1})
			if err := conn.Write(t.Context(), websocket.MessageText, msg); err != nil {
				t.Fatal(err)
			}
		}
		_ = conn.Close(websocket.StatusNormalClosure, "bye")
		waitFor(t, "disconnect drained all queued events and unmounted", func() bool {
			return unmounted.Load()
		})
		if handled.Load() != 5 || canceled.Load() != 0 {
			t.Fatalf("handled=%d canceled=%d, want handled=5 canceled=0", handled.Load(), canceled.Load())
		}
	})

	t.Run("stuck handler on disconnect stops after drain timeout", func(t *testing.T) {
		prev := disconnectDrainTimeout
		disconnectDrainTimeout = 100 * time.Millisecond
		t.Cleanup(func() { disconnectDrainTimeout = prev })

		started := make(chan struct{})
		canceled := make(chan struct{})
		var unmounted atomic.Bool

		h := staticHandler()
		h.HandleEvent("hang", func(ctx context.Context, s *Socket, _ Params) (any, error) {
			close(started)
			<-ctx.Done()
			close(canceled)
			return s.Assigns(), nil
		})
		h.HandleUnmount(func(*Socket) error {
			unmounted.Store(true)
			return nil
		})
		_, url := newIDTestServer(t, h)
		conn, _ := connectPage(t, url, "", "")
		readPatches(t, conn)
		msg, _ := json.Marshal(Event{T: "hang", ID: 1})
		if err := conn.Write(t.Context(), websocket.MessageText, msg); err != nil {
			t.Fatal(err)
		}
		<-started
		_ = conn.Close(websocket.StatusNormalClosure, "bye")
		select {
		case <-canceled:
		case <-time.After(2 * time.Second):
			t.Fatal("stuck handler ctx was not cancelled after drain timeout")
		}
		waitFor(t, "unmounted after drain timeout", unmounted.Load)
	})

	t.Run("mount goroutine calling Self with mount ctx waits for backpressure", func(t *testing.T) {
		var handled, selfErrs atomic.Int32
		done := make(chan struct{})
		h := staticHandler()
		h.MountHandler = func(mctx context.Context, s *Socket) (any, error) {
			if s.Connected() {
				s.mailbox.mu.Lock()
				s.mailbox.limit = 4
				s.mailbox.mu.Unlock()
				go func() {
					defer close(done)
					for i := range 50 {
						if err := s.Self(mctx, "work", i); err != nil {
							selfErrs.Add(1)
							return
						}
					}
				}()
			}
			return "ok", nil
		}
		h.HandleSelf("work", func(_ context.Context, s *Socket, _ any) (any, error) {
			time.Sleep(time.Millisecond)
			handled.Add(1)
			return s.Assigns(), nil
		})
		_, url := newIDTestServer(t, h)
		conn, _ := connectPage(t, url, "", "")
		readPatches(t, conn)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("mount goroutine timed out sending Self events")
		}
		if handled.Load() != 50 || selfErrs.Load() != 0 {
			t.Fatalf("handled=%d selfErrs=%d, want handled=50 selfErrs=0", handled.Load(), selfErrs.Load())
		}
	})

	t.Run("overflow before startActor marks stopped closes done and skips unmount", func(t *testing.T) {
		var unmounts atomic.Int32
		h := staticHandler()
		h.HandleUnmount(func(*Socket) error {
			unmounts.Add(1)
			return nil
		})
		e := NewHttpHandler(t.Context(), h)
		sock := newSocket(e, "prestart-overflow")
		sock.useActor.Store(true)
		sock.pendingMount.Store(true)
		sock.mailbox.limit = 4
		closedSlow := make(chan struct{}, 1)
		sock.closeSlow = func() {
			select {
			case closedSlow <- struct{}{}:
			default:
			}
		}
		_, _ = sock.mailbox.enqueueOrClose(func(context.Context) {
			t.Error("mount task ran after pre-start overflow")
		})
		e.AddSocket(sock)

		overflowed := false
		for range 10 {
			if !sock.enqueueOrOverflow(func(context.Context) {}) {
				overflowed = true
				break
			}
		}
		if !overflowed {
			t.Fatal("expected pre-start mailbox overflow")
		}
		select {
		case <-closedSlow:
		case <-time.After(2 * time.Second):
			t.Fatal("closeSlow not triggered on pre-start overflow")
		}
		select {
		case <-sock.done:
		case <-time.After(2 * time.Second):
			t.Fatal("sock.done not closed on pre-start overflow")
		}
		sock.startActor(t.Context())
		if sock.actorStarted.Load() {
			t.Fatal("startActor started an overflowed socket")
		}
		e.DeleteSocket(sock)
		if unmounts.Load() != 0 {
			t.Fatalf("unmounts = %d, want 0", unmounts.Load())
		}
	})

	t.Run("cross-socket Render does not deadlock", func(t *testing.T) {
		var peersMu sync.Mutex
		peers := map[SocketID]*Socket{}
		var unmounts atomic.Int32
		entered := make(chan struct{}, 2)
		release := make(chan struct{})

		h := staticHandler()
		h.HandleEvent("render-peer", func(ctx context.Context, s *Socket, p Params) (any, error) {
			entered <- struct{}{}
			<-release
			peersMu.Lock()
			peer := peers[SocketID(p.String("peer"))]
			peersMu.Unlock()
			if peer == nil {
				return nil, errors.New("missing peer")
			}
			if err := peer.Render(ctx); err != nil {
				return nil, err
			}
			return s.Assigns(), nil
		})
		h.HandleUnmount(func(*Socket) error {
			unmounts.Add(1)
			return nil
		})

		e, url := newIDTestServer(t, h)
		c1, d1 := connectPage(t, url, "?"+cookieSocketID+"=rpeer-a", "")
		c2, d2 := connectPage(t, url, "?"+cookieSocketID+"=rpeer-b", "")
		readPatches(t, c1)
		readPatches(t, c2)
		s1, err := e.GetSocket(d1.ID)
		if err != nil {
			t.Fatal(err)
		}
		s2, err := e.GetSocket(d2.ID)
		if err != nil {
			t.Fatal(err)
		}
		peersMu.Lock()
		peers[d1.ID] = s1
		peers[d2.ID] = s2
		peersMu.Unlock()

		sendRender := func(conn *websocket.Conn, peer SocketID) {
			payload, _ := json.Marshal(map[string]string{"peer": string(peer)})
			msg, _ := json.Marshal(Event{T: "render-peer", ID: 1, Data: payload})
			if err := conn.Write(t.Context(), websocket.MessageText, msg); err != nil {
				t.Errorf("write failed: %v", err)
			}
		}
		sendRender(c1, d2.ID)
		sendRender(c2, d1.ID)
		<-entered
		<-entered
		close(release)

		waitForAck(t, c1, 1)
		waitForAck(t, c2, 1)
		_ = c1.Close(websocket.StatusNormalClosure, "bye")
		_ = c2.Close(websocket.StatusNormalClosure, "bye")
		waitFor(t, "both render peers unmounted", func() bool {
			return unmounts.Load() == 2
		})
	})

	t.Run("pendingMount skips unmount only until mount enters", func(t *testing.T) {
		var unmounts atomic.Int32
		h := staticHandler()
		h.HandleUnmount(func(*Socket) error {
			unmounts.Add(1)
			return nil
		})
		e := NewHttpHandler(t.Context(), h)

		sock1 := newSocket(e, "pm-1")
		sock1.pendingMount.Store(true)
		e.AddSocket(sock1)
		e.DeleteSocket(sock1)
		if unmounts.Load() != 0 {
			t.Fatalf("unmounts with pendingMount=true = %d, want 0", unmounts.Load())
		}

		sock2 := newSocket(e, "pm-2")
		sock2.pendingMount.Store(false)
		e.AddSocket(sock2)
		e.DeleteSocket(sock2)
		if unmounts.Load() != 1 {
			t.Fatalf("unmounts with pendingMount=false = %d, want 1", unmounts.Load())
		}
	})

	t.Run("disconnect drains quick handlers, slow mounts, many events, and eventErrors", func(t *testing.T) {
		runCase := func(t *testing.T, conns, events int, handlerDelay, mountDelay time.Duration, firstErrors bool) {
			t.Helper()
			var handled, canceled atomic.Int64
			h := staticHandler()
			h.MountHandler = func(_ context.Context, s *Socket) (any, error) {
				if s.Connected() && mountDelay > 0 {
					time.Sleep(mountDelay)
				}
				return 0, nil
			}
			h.HandleEvent("inc", func(ctx context.Context, s *Socket, p Params) (any, error) {
				if handlerDelay > 0 {
					time.Sleep(handlerDelay)
				}
				if ctx.Err() != nil {
					canceled.Add(1)
				}
				handled.Add(1)
				if firstErrors && p.Int("i") == 0 {
					return s.Assigns(), errors.New("first err")
				}
				return s.Assigns(), nil
			})
			_, url := newIDTestServer(t, h)
			lossy := 0
			for i := range conns {
				before := handled.Load()
				conn, _ := connectPage(t, url, fmt.Sprintf("?%s=dr-%d", cookieSocketID, i), "")
				for j := range events {
					d, _ := json.Marshal(map[string]int{"i": j})
					b, _ := json.Marshal(Event{T: "inc", ID: j + 1, Data: d})
					if err := conn.Write(t.Context(), websocket.MessageText, b); err != nil {
						t.Fatal(err)
					}
				}
				_ = conn.Close(websocket.StatusNormalClosure, "bye")
				deadline := time.Now().Add(500*time.Millisecond + time.Duration(events)*handlerDelay)
				for handled.Load()-before < int64(events) && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				if handled.Load()-before < int64(events) {
					lossy++
				}
			}
			if lossy > 0 || canceled.Load() > 0 {
				t.Fatalf("lossy=%d/%d handled=%d/%d canceled=%d", lossy, conns, handled.Load(), conns*events, canceled.Load())
			}
		}

		t.Run("instant handlers", func(t *testing.T) { runCase(t, 20, 5, 0, 0, false) })
		t.Run("slow mount", func(t *testing.T) { runCase(t, 20, 1, time.Millisecond, 20*time.Millisecond, false) })
		t.Run("many events", func(t *testing.T) { runCase(t, 10, 30, 2*time.Millisecond, 0, false) })
		t.Run("eventErrors write failure", func(t *testing.T) { runCase(t, 20, 5, 0, 0, true) })
	})

	t.Run("close codes distinguish shutdown from panic and overflow", func(t *testing.T) {
		pumpClose := func(c *websocket.Conn) chan websocket.StatusCode {
			closed := make(chan websocket.StatusCode, 1)
			go func() {
				for {
					if _, _, err := c.Read(context.Background()); err != nil {
						closed <- websocket.CloseStatus(err)
						return
					}
				}
			}()
			return closed
		}

		// Shutdown must close with StatusServiceRestart (1012) so clients reconnect, never StatusInternalError (1011).
		for range 20 {
			h := staticHandler()
			h.HandleEvent("ping", func(context.Context, *Socket, Params) (any, error) { return nil, nil })
			base, stop := context.WithCancel(context.Background())
			srv := httptest.NewUnstartedServer(NewHttpHandler(context.Background(), h))
			srv.Config.BaseContext = func(net.Listener) context.Context { return base }
			srv.Start()
			c, _ := connectPage(t, srv.URL, "", "")
			acks := make(chan int, 4)
			closed := make(chan websocket.StatusCode, 1)
			go func() {
				for {
					_, b, err := c.Read(context.Background())
					if err != nil {
						closed <- websocket.CloseStatus(err)
						return
					}
					var ev Event
					if json.Unmarshal(b, &ev) == nil && ev.T == EventAck {
						acks <- ev.ID
					}
				}
			}()
			b, _ := json.Marshal(Event{T: "ping", ID: 1})
			if err := c.Write(t.Context(), websocket.MessageText, b); err != nil {
				srv.Close()
				t.Fatal(err)
			}
			<-acks
			stop()
			code := <-closed
			srv.Close()
			if code == websocket.StatusInternalError || code != websocket.StatusServiceRestart {
				t.Fatalf("shutdown close status = %d, want %d", code, websocket.StatusServiceRestart)
			}
		}

		// Panics must close with StatusInternalError (1011), never StatusGoingAway (1001).
		h := staticHandler()
		boom := func(context.Context, *Socket, any) (any, error) { panic("boom") }
		h.HandleSelf("boom", boom)
		h.HandleEvent("evboom", func(context.Context, *Socket, Params) (any, error) { panic("boom") })
		h.HandleEvent("selfboom", func(ctx context.Context, s *Socket, _ Params) (any, error) { return nil, s.Self(ctx, "boom", nil) })
		h.HandleEvent("bcboom", func(ctx context.Context, s *Socket, _ Params) (any, error) { return nil, s.Broadcast("boom", nil) })
		e, url := newIDTestServer(t, h)
		e.BroadcastLimiter = nil
		for _, ev := range []string{"evboom", "selfboom", "bcboom"} {
			for range 20 {
				c, _ := connectPage(t, url, "", "")
				closed := pumpClose(c)
				b, _ := json.Marshal(Event{T: ev, ID: 1})
				if err := c.Write(t.Context(), websocket.MessageText, b); err != nil {
					t.Fatal(err)
				}
				code := <-closed
				if code != websocket.StatusInternalError {
					t.Fatalf("%s close status = %d, want %d", ev, code, websocket.StatusInternalError)
				}
			}
		}

		// Overflow must not close with StatusGoingAway (1001).
		ovH := staticHandler()
		block := make(chan struct{})
		full := make(chan *Socket, 1)
		ovH.HandleEvent("hold", func(ctx context.Context, s *Socket, _ Params) (any, error) {
			s.mailbox.mu.Lock()
			s.mailbox.limit = 2
			s.mailbox.mu.Unlock()
			full <- s
			<-block
			return nil, nil
		})
		_, ovURL := newIDTestServer(t, ovH)
		c, _ := connectPage(t, ovURL, "", "")
		closed := pumpClose(c)
		b, _ := json.Marshal(Event{T: "hold", ID: 1})
		if err := c.Write(t.Context(), websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
		sock := <-full
		sock.enqueueOrOverflow(func(context.Context) {})
		sock.enqueueOrOverflow(func(context.Context) {})
		sock.enqueueOrOverflow(func(context.Context) {})
		close(block)
		code := <-closed
		if code == websocket.StatusGoingAway {
			t.Fatalf("overflow close status = %d, want non-1001 reconnectable code", code)
		}
	})

	t.Run("on-actor Self loop returns ErrMailboxFull past limit without dropping accepted work", func(t *testing.T) {
		h := staticHandler()
		var accepted, fullErrs, otherErrs, handled atomic.Int64
		h.HandleSelf("n", func(context.Context, *Socket, any) (any, error) {
			handled.Add(1)
			return nil, nil
		})
		h.HandleEvent("fan", func(ctx context.Context, s *Socket, _ Params) (any, error) {
			for range 2000 {
				err := s.Self(ctx, "n", nil)
				switch {
				case err == nil:
					accepted.Add(1)
				case errors.Is(err, ErrMailboxFull):
					fullErrs.Add(1)
				default:
					otherErrs.Add(1)
				}
			}
			return nil, nil
		})
		h.HandleEvent("ping", func(context.Context, *Socket, Params) (any, error) { return nil, nil })
		_, url := newIDTestServer(t, h)
		conn, _ := connectPage(t, url, "", "")
		readPatches(t, conn)
		for i, ev := range []string{"fan", "ping"} {
			b, _ := json.Marshal(Event{T: ev, ID: i + 1})
			if err := conn.Write(t.Context(), websocket.MessageText, b); err != nil {
				t.Fatal(err)
			}
		}
		waitForAck(t, conn, 1)
		waitForAck(t, conn, 2)
		waitFor(t, "all accepted Self calls handled", func() bool {
			return handled.Load() == accepted.Load()
		})
		if accepted.Load() != maxMailboxSize || fullErrs.Load() != 2000-maxMailboxSize || otherErrs.Load() != 0 {
			t.Fatalf("accepted=%d fullErrs=%d otherErrs=%d handled=%d", accepted.Load(), fullErrs.Load(), otherErrs.Load(), handled.Load())
		}
	})

	t.Run("full mailbox external Self and client event wait instead of closing", func(t *testing.T) {
		h := staticHandler()
		release := make(chan struct{})
		full := make(chan *Socket, 1)
		var accepted, handled, pings atomic.Int64
		h.HandleSelf("n", func(context.Context, *Socket, any) (any, error) {
			handled.Add(1)
			return nil, nil
		})
		h.HandleSelf("ext", func(context.Context, *Socket, any) (any, error) { return nil, nil })
		h.HandleEvent("ping", func(context.Context, *Socket, Params) (any, error) {
			pings.Add(1)
			return nil, nil
		})
		h.HandleEvent("fill", func(ctx context.Context, s *Socket, _ Params) (any, error) {
			for range maxMailboxSize {
				if s.Self(ctx, "n", nil) == nil {
					accepted.Add(1)
				}
			}
			full <- s
			<-release
			return nil, nil
		})
		_, url := newIDTestServer(t, h)
		conn, _ := connectPage(t, url, "", "")
		readPatches(t, conn)
		fillMsg, _ := json.Marshal(Event{T: "fill", ID: 1})
		if err := conn.Write(t.Context(), websocket.MessageText, fillMsg); err != nil {
			t.Fatal(err)
		}
		sock := <-full
		pingMsg, _ := json.Marshal(Event{T: "ping", ID: 2})
		if err := conn.Write(t.Context(), websocket.MessageText, pingMsg); err != nil {
			t.Fatal(err)
		}
		extErr := make(chan error, 1)
		go func() { extErr <- sock.Self(context.Background(), "ext", nil) }()
		time.Sleep(100 * time.Millisecond)
		close(release)
		waitForAck(t, conn, 1)
		waitForAck(t, conn, 2)
		if err := <-extErr; err != nil {
			t.Fatalf("external Self err = %v, want nil", err)
		}
		waitFor(t, "all accepted Self calls handled", func() bool {
			return handled.Load() == accepted.Load() && pings.Load() == 1
		})
	})

	t.Run("PubSub Receive burst delivers all messages without closing socket", func(t *testing.T) {
		const n = 3000
		var handled atomic.Int32
		h := staticHandler()
		h.HandleSelf("n", func(_ context.Context, _ *Socket, _ any) (any, error) {
			handled.Add(1)
			time.Sleep(200 * time.Microsecond)
			return nil, nil
		})
		h.HandleEvent("ping", func(context.Context, *Socket, Params) (any, error) { return nil, nil })
		e, url := newIDTestServer(t, h)
		ps := NewPubSub(t.Context(), NewLocalTransport())
		ps.Subscribe("topic", e)
		conn, _ := connectPage(t, url, "", "")
		readPatches(t, conn)
		ping1, _ := json.Marshal(Event{T: "ping", ID: 1})
		if err := conn.Write(t.Context(), websocket.MessageText, ping1); err != nil {
			t.Fatal(err)
		}
		waitForAck(t, conn, 1)
		for i := range n {
			ps.Receive("topic", Event{T: "n", SelfData: i})
		}
		ping2, _ := json.Marshal(Event{T: "ping", ID: 2})
		if err := conn.Write(t.Context(), websocket.MessageText, ping2); err != nil {
			t.Fatal(err)
		}
		waitForAck(t, conn, 2)
		if handled.Load() != n {
			t.Fatalf("handled = %d, want %d", handled.Load(), n)
		}
	})

	t.Run("stuck sockets share broadcast deadline and do not delay healthy socket", func(t *testing.T) {
		prev := broadcastEnqueueTimeout
		broadcastEnqueueTimeout = 150 * time.Millisecond
		t.Cleanup(func() { broadcastEnqueueTimeout = prev })

		h := staticHandler()
		release := make(chan struct{})
		defer close(release)
		full := make(chan struct{}, 16)
		gotHealthy := make(chan time.Time, 1)
		var healthy atomic.Pointer[Socket]
		h.HandleSelf("n", func(context.Context, *Socket, any) (any, error) { return nil, nil })
		h.HandleSelf("bc", func(_ context.Context, s *Socket, _ any) (any, error) {
			if s == healthy.Load() {
				gotHealthy <- time.Now()
			}
			return nil, nil
		})
		h.HandleEvent("fill", func(ctx context.Context, s *Socket, _ Params) (any, error) {
			for range maxMailboxSize {
				_ = s.Self(ctx, "n", nil)
			}
			full <- struct{}{}
			<-release
			return nil, nil
		})
		h.HandleEvent("me", func(_ context.Context, s *Socket, _ Params) (any, error) {
			healthy.Store(s)
			return nil, nil
		})
		e, url := newIDTestServer(t, h)
		e.BroadcastLimiter = nil
		for range 10 {
			c, _ := connectPage(t, url, "", "")
			readPatches(t, c)
			b, _ := json.Marshal(Event{T: "fill", ID: 1})
			if err := c.Write(t.Context(), websocket.MessageText, b); err != nil {
				t.Fatal(err)
			}
			<-full
		}
		hc, _ := connectPage(t, url, "", "")
		readPatches(t, hc)
		b, _ := json.Marshal(Event{T: "me", ID: 1})
		if err := hc.Write(t.Context(), websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
		waitForAck(t, hc, 1)

		start := time.Now()
		if err := e.Broadcast("bc", nil); err != nil {
			t.Fatal(err)
		}
		total := time.Since(start)
		at := (<-gotHealthy).Sub(start)
		if at > 150*time.Millisecond {
			t.Fatalf("healthy socket delayed by %v", at)
		}
		if total > time.Second {
			t.Fatalf("Broadcast took %v, expected shared deadline near %v", total, broadcastEnqueueTimeout)
		}
	})

	t.Run("broadcast from handler with full own mailbox does not deadlock", func(t *testing.T) {
		for _, withPubSub := range []bool{false, true} {
			name := "direct"
			if withPubSub {
				name = "pubsub"
			}
			t.Run(name, func(t *testing.T) {
				h := staticHandler()
				took := make(chan time.Duration, 1)
				h.HandleSelf("n", func(context.Context, *Socket, any) (any, error) { return nil, nil })
				h.HandleEvent("go", func(ctx context.Context, s *Socket, _ Params) (any, error) {
					for range maxMailboxSize {
						_ = s.Self(ctx, "n", nil)
					}
					start := time.Now()
					for range 3 {
						_ = s.Broadcast("n", nil)
					}
					took <- time.Since(start)
					return nil, nil
				})
				e, url := newIDTestServer(t, h)
				e.BroadcastLimiter = nil
				if withPubSub {
					NewPubSub(t.Context(), NewLocalTransport()).Subscribe("x", e)
				}
				c, _ := connectPage(t, url, "", "")
				readPatches(t, c)
				b, _ := json.Marshal(Event{T: "go", ID: 1})
				if err := c.Write(t.Context(), websocket.MessageText, b); err != nil {
					t.Fatal(err)
				}
				select {
				case d := <-took:
					if d > 3*time.Second {
						t.Fatalf("broadcast from full handler blocked for %v", d)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("broadcast from full handler deadlocked")
				}
			})
		}
	})
}

func requireWSClosed(t *testing.T, conn *websocket.Conn, timeout time.Duration) {
	t.Helper()
	rctx, rcancel := context.WithTimeout(t.Context(), timeout)
	defer rcancel()
	for {
		_, _, err := conn.Read(rctx)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("timed out after %v waiting for websocket to close", timeout)
			}
			return
		}
	}
}

func waitForAck(t *testing.T, conn *websocket.Conn, id int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ev := readEvent(t, conn)
		if ev.T == EventAck && ev.ID == id {
			return
		}
	}
	t.Fatalf("timed out waiting for ack %d", id)
}
