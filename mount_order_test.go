package live

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func dialAndSend(t *testing.T, h *Handler, event string) *websocket.Conn {
	t.Helper()
	h.RenderHandler = func(ctx context.Context, rc *RenderContext) (io.Reader, error) {
		return strings.NewReader("<html><body>page</body></html>"), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	server := httptest.NewServer(NewHttpHandler(ctx, h))
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
		cancel()
	})
	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Cookie": {cookieSocketID + "=one"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	data, err := json.Marshal(Event{T: event, ID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(t.Context(), websocket.MessageText, data); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestEventsWaitForMount(t *testing.T) {
	for _, event := range []string{"click", EventParams} {
		t.Run(event, func(t *testing.T) {
			seen := make(chan any, 2)
			mounting := make(chan struct{})
			h := NewHandler()
			h.MountHandler = func(ctx context.Context, s *Socket) (any, error) {
				close(mounting)
				// Long enough for the event to arrive.
				time.Sleep(200 * time.Millisecond)
				return "mounted", nil
			}
			handle := func(ctx context.Context, s *Socket, p Params) (any, error) {
				seen <- s.Assigns()
				return s.Assigns(), nil
			}
			h.HandleEvent("click", handle)
			if event == EventParams {
				h.HandleParams(handle)
			}
			dialAndSend(t, h, event)
			<-mounting
			// Params are also handled once as part of the mount.
			for range cap(seen) {
				select {
				case got := <-seen:
					if got != "mounted" {
						t.Errorf("handler ran with %v assigned, want what the mount returned", got)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("handler did not run")
				}
				if event != EventParams {
					break
				}
			}
		})
	}
}

func TestEventsDroppedWhenMountFails(t *testing.T) {
	handled := make(chan struct{}, 1)
	h := NewHandler()
	h.MountHandler = func(ctx context.Context, s *Socket) (any, error) {
		time.Sleep(50 * time.Millisecond)
		return nil, errors.New("no")
	}
	h.HandleEvent("click", func(ctx context.Context, s *Socket, p Params) (any, error) {
		handled <- struct{}{}
		return nil, nil
	})
	conn := dialAndSend(t, h, "click")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			if ctx.Err() != nil {
				t.Fatal("connection was not closed")
			}
			break
		}
	}
	select {
	case <-handled:
		t.Error("event was handled without a mount")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestMountFailureWithoutMessageDoesNotLeakGoroutine(t *testing.T) {
	h := NewHandler()
	h.MountHandler = func(ctx context.Context, s *Socket) (any, error) {
		return nil, errors.New("no")
	}
	h.RenderHandler = func(ctx context.Context, rc *RenderContext) (io.Reader, error) {
		return strings.NewReader("<html><body>page</body></html>"), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	server := httptest.NewServer(NewHttpHandler(ctx, h))
	defer func() {
		server.CloseClientConnections()
		server.Close()
		cancel()
	}()

	baseline := runtime.NumGoroutine()
	const conns = 30
	for range conns {
		conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Cookie": {cookieSocketID + "=one"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		readCtx, readCancel := context.WithTimeout(t.Context(), 5*time.Second)
		for {
			if _, _, err := conn.Read(readCtx); err != nil {
				if readCtx.Err() != nil {
					readCancel()
					_ = conn.CloseNow()
					t.Fatal("connection was not closed")
				}
				break
			}
		}
		readCancel()
		_ = conn.CloseNow()
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine()-baseline < 10 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("goroutines grew from %d to %d after %d failed mounts", baseline, runtime.NumGoroutine(), conns)
}
