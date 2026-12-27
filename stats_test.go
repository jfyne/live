package live

import (
	"context"
	"encoding/json"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestSnapshotNilAndStoppedEngine(t *testing.T) {
	var nilSock *Socket
	if got := nilSock.Snapshot(); got.ID != "" || got.Connected {
		t.Fatalf("expected zero SocketSnapshot for nil socket, got %+v", got)
	}
	var nilEngine *Engine
	if got := nilEngine.Snapshot(); got.ActiveSockets != 0 || got.TotalConnections != 0 {
		t.Fatalf("expected zero EngineSnapshot for nil engine, got %+v", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	e := NewHttpHandler(ctx, NewHandler())
	cancel()
	<-e.done

	got := e.Snapshot()
	if got.ActiveSockets != 0 || len(got.Sockets) != 0 {
		t.Fatalf("expected empty snapshot on stopped engine, got %+v", got)
	}
}

func TestEngineAndSocketSnapshotLifecycle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	inHandlerSnap := make(chan EngineSnapshot, 1)
	h := NewHandler(
		WithTemplateRenderer(template.Must(template.New("stats").Parse(`<div>{{.Assigns}}</div>`))),
	)
	h.MountHandler = func(_ context.Context, _ *Socket) (any, error) {
		return 0, nil
	}
	h.HandleEvent("inc", func(ctx context.Context, s *Socket, _ Params) (any, error) {
		n, _ := s.Assigns().(int)
		// Calling Engine.Snapshot() from inside the actor must never deadlock.
		select {
		case inHandlerSnap <- s.engine.Snapshot():
		default:
		}
		if err := s.Self(ctx, "after", 10); err != nil {
			return nil, err
		}
		return n + 1, nil
	})
	h.HandleSelf("after", func(_ context.Context, s *Socket, data any) (any, error) {
		n, _ := s.Assigns().(int)
		add, _ := data.(int)
		return n + add, nil
	})
	h.HandleSelf("ping", func(_ context.Context, s *Socket, _ any) (any, error) {
		return s.Assigns(), nil
	})

	eng := NewHttpHandler(ctx, h)
	srv := httptest.NewServer(eng)
	defer srv.Close()

	// Initial HTTP GET to render a page with socket ID.
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatalf("GET failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unexpected status: %d", resp.StatusCode)
	}
	if !strings.Contains(string(body), "live-socket-id") {
		t.Fatalf("expected live-socket-id in initial render")
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn1, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial conn1: %v", err)
	}
	defer conn1.Close(websocket.StatusNormalClosure, "")
	readUntilType(t, ctx, conn1, EventConnect)

	conn2, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial conn2: %v", err)
	}
	defer conn2.Close(websocket.StatusNormalClosure, "")
	readUntilType(t, ctx, conn2, EventConnect)

	// Send client event on conn1 (which triggers Self + Snapshot inside actor).
	evBytes, err := json.Marshal(Event{T: "inc", ID: 1})
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	if err := conn1.Write(ctx, websocket.MessageText, evBytes); err != nil {
		t.Fatalf("write inc: %v", err)
	}
	readUntilType(t, ctx, conn1, EventAck)

	select {
	case snap := <-inHandlerSnap:
		if snap.ActiveSockets != 2 {
			t.Fatalf("expected 2 active sockets from inside actor, got %d", snap.ActiveSockets)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for in-handler snapshot")
	}

	if err := eng.Broadcast("ping", nil); err != nil {
		t.Fatalf("broadcast: %v", err)
	}

	// Wait briefly for Self + Broadcast tasks to finish on both actors.
	deadline := time.Now().Add(2 * time.Second)
	var snap EngineSnapshot
	for time.Now().Before(deadline) {
		snap = eng.Snapshot()
		if snap.TotalEvents >= 1 && snap.TotalSelfEvents >= 3 && snap.TotalBroadcasts >= 1 && snap.TotalRenders >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if snap.ActiveSockets != 2 || len(snap.Sockets) != 2 {
		t.Fatalf("expected 2 active sockets, got %+v", snap)
	}
	if snap.TotalConnections < 2 {
		t.Fatalf("expected TotalConnections >= 2, got %d", snap.TotalConnections)
	}
	if snap.TotalEvents != 1 {
		t.Fatalf("expected TotalEvents == 1, got %d", snap.TotalEvents)
	}
	if snap.TotalSelfEvents < 3 {
		t.Fatalf("expected TotalSelfEvents >= 3 (after + 2x ping), got %d", snap.TotalSelfEvents)
	}
	if snap.TotalBroadcasts != 1 {
		t.Fatalf("expected TotalBroadcasts == 1, got %d", snap.TotalBroadcasts)
	}
	if snap.TotalRenders < 2 {
		t.Fatalf("expected TotalRenders >= 2, got %d", snap.TotalRenders)
	}

	// Verify deterministic ordering: ConnectedAt ascending, then ID ascending.
	s0, s1 := snap.Sockets[0], snap.Sockets[1]
	if s0.ConnectedAt.After(s1.ConnectedAt) || (s0.ConnectedAt.Equal(s1.ConnectedAt) && s0.ID > s1.ID) {
		t.Fatalf("sockets not sorted deterministically: %+v vs %+v", s0, s1)
	}
	if s0.MailboxLimit <= 0 || s1.MailboxLimit <= 0 {
		t.Fatalf("expected positive MailboxLimit, got %d and %d", s0.MailboxLimit, s1.MailboxLimit)
	}

	// Delete one socket and verify TotalDisconnects increments.
	target, err := eng.GetSocket(s0.ID)
	if err != nil {
		t.Fatalf("GetSocket(%s): %v", s0.ID, err)
	}
	eng.DeleteSocket(target)

	afterDel := eng.Snapshot()
	if afterDel.ActiveSockets != 1 {
		t.Fatalf("expected 1 active socket after DeleteSocket, got %d", afterDel.ActiveSockets)
	}
	if afterDel.TotalDisconnects < 1 {
		t.Fatalf("expected TotalDisconnects >= 1, got %d", afterDel.TotalDisconnects)
	}
}

func readUntilType(t *testing.T, ctx context.Context, conn *websocket.Conn, want string) Event {
	t.Helper()
	rCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for {
		_, data, err := conn.Read(rCtx)
		if err != nil {
			t.Fatalf("read waiting for %q: %v", want, err)
		}
		var ev Event
		if err := json.Unmarshal(data, &ev); err != nil {
			t.Fatalf("unmarshal event: %v", err)
		}
		if ev.T == want {
			return ev
		}
	}
}

func TestDisconnectSocketLetsClientReconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := NewHandler(
		WithTemplateRenderer(template.Must(template.New("kick").Parse(`<div>{{.Assigns}}</div>`))),
	)
	h.MountHandler = func(context.Context, *Socket) (any, error) { return "ok", nil }
	e := NewHttpHandler(ctx, h)
	e.DisconnectSocket(nil)
	srv := httptest.NewServer(e)
	defer srv.Close()

	for name, tc := range map[string]struct {
		drop func(*Socket)
		want websocket.StatusCode
	}{
		"DisconnectSocket": {e.DisconnectSocket, websocket.StatusServiceRestart},
		"DeleteSocket":     {e.DeleteSocket, websocket.StatusGoingAway},
	} {
		t.Run(name, func(t *testing.T) {
			rCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			defer stop()
			conn, _, err := websocket.Dial(rCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer conn.CloseNow()
			if _, _, err := conn.Read(rCtx); err != nil {
				t.Fatalf("read connect: %v", err)
			}
			sock, err := e.GetSocket(e.Snapshot().Sockets[0].ID)
			if err != nil {
				t.Fatalf("GetSocket: %v", err)
			}
			go tc.drop(sock)
			for err == nil {
				_, _, err = conn.Read(rCtx)
			}
			if got := websocket.CloseStatus(err); got != tc.want {
				t.Fatalf("close status = %d, want %d (%v)", got, tc.want, err)
			}
		})
	}
}
