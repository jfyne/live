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
		_, _ = sock.mailbox.enqueue(func(aCtx context.Context) {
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
		_, _ = sock.mailbox.enqueue(func(context.Context) {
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
		if !sock.enqueueMailbox(func(context.Context) {
			close(started)
			<-block
		}) {
			t.Fatal("initial task rejected")
		}
		<-started

		overflowed := false
		for range 10 {
			if !sock.enqueueMailbox(func(context.Context) {}) {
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
		_, _ = sock.mailbox.enqueue(func(context.Context) {
			t.Error("mount task ran after pre-start overflow")
		})
		e.AddSocket(sock)

		overflowed := false
		for range 10 {
			if !sock.enqueueMailbox(func(context.Context) {}) {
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
