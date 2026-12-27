package live

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// slowAckListener holds the server's write of an ack until shutdown begins,
// so the shutdown lands while the ack is being written.
type slowAckListener struct {
	net.Listener
	shutdown <-chan struct{}
	writing  chan struct{}
	once     sync.Once
}

func (l *slowAckListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &slowAckConn{Conn: c, l: l}, nil
}

type slowAckConn struct {
	net.Conn
	l *slowAckListener
}

func (c *slowAckConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if bytes.Contains(b, []byte(`"t":"ack"`)) {
		c.l.once.Do(func() { close(c.l.writing) })
		select {
		case <-c.l.shutdown:
		case <-time.After(2 * time.Second):
		}
		time.Sleep(10 * time.Millisecond)
	}
	return n, err
}

func TestShutdownDuringWriteClosesServiceRestart(t *testing.T) {
	h := staticHandler()
	h.HandleEvent("ping", func(context.Context, *Socket, Params) (any, error) { return nil, nil })
	base, shutdown := context.WithCancel(t.Context())
	defer shutdown()
	srv := httptest.NewUnstartedServer(NewHttpHandler(t.Context(), h))
	l := &slowAckListener{Listener: srv.Listener, shutdown: base.Done(), writing: make(chan struct{})}
	srv.Listener = l
	srv.Config.BaseContext = func(net.Listener) context.Context { return base }
	srv.Start()
	defer srv.Close()

	conn, _ := connectPage(t, srv.URL, "", "")
	writeRaw(t, conn, `{"t":"ping","i":1}`)
	readAck(t, conn, 1)
	select {
	case <-l.writing:
	case <-time.After(time.Second):
		t.Fatal("ack write was not intercepted")
	}
	shutdown()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_, _, err := conn.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusServiceRestart {
		t.Fatalf("read after shutdown during a write = %v (status %d), want service restart", err, websocket.CloseStatus(err))
	}
}

// A clean shutdown, where one context ends both the engine and the requests
// (as with http.Server.BaseContext on SIGTERM), must close with
// StatusServiceRestart every time, so the client reconnects. Whichever of the
// request context or the stopped actor the engine sees first, never 1001.
func TestShutdownClosesServiceRestart(t *testing.T) {
	for i := range 50 {
		h := staticHandler()
		h.HandleEvent("ping", func(context.Context, *Socket, Params) (any, error) { return nil, nil })
		ctx, stop := context.WithCancel(context.Background())
		srv := httptest.NewUnstartedServer(NewHttpHandler(ctx, h))
		srv.Config.BaseContext = func(net.Listener) context.Context { return ctx }
		srv.Start()

		conn, _ := connectPage(t, srv.URL, "", "")
		if i%2 == 1 {
			writeRaw(t, conn, `{"t":"ping","i":1}`)
			readAck(t, conn, 1)
			writeRaw(t, conn, `{"t":"ping","i":2}`)
		}
		stop()
		rctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		var err error
		for err == nil {
			_, _, err = conn.Read(rctx)
		}
		cancel()
		srv.Close()
		if status := websocket.CloseStatus(err); status != websocket.StatusServiceRestart {
			t.Fatalf("run %d: close after shutdown = %v (status %d), want service restart", i, err, status)
		}
	}
}

// A deadline on the request (a handler in front ending connections now and
// then) must close with StatusServiceRestart and send no error event. The
// server is held writing an ack when the deadline lands, while one event
// waits on the actor and another waits to reach it.
func TestRequestDeadlineClosesServiceRestart(t *testing.T) {
	for i := range 20 {
		h := staticHandler()
		h.HandleEvent("ping", func(context.Context, *Socket, Params) (any, error) { return nil, nil })
		h.HandleEvent("wait", func(ctx context.Context, _ *Socket, _ Params) (any, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		e := NewHttpHandler(t.Context(), h)
		expired := make(chan struct{})
		var expireOnce sync.Once
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), 300*time.Millisecond)
			defer cancel()
			context.AfterFunc(ctx, func() { expireOnce.Do(func() { close(expired) }) })
			e.ServeHTTP(w, r.WithContext(ctx))
		}))
		l := &slowAckListener{Listener: srv.Listener, shutdown: expired, writing: make(chan struct{})}
		srv.Listener = l
		srv.Start()

		conn, _ := connectPage(t, srv.URL, "", "")
		writeRaw(t, conn, `{"t":"ping","i":1}`)
		writeRaw(t, conn, `{"t":"wait","i":2}`)
		writeRaw(t, conn, `{"t":"ping","i":3}`)
		rctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		var err error
		for {
			var b []byte
			_, b, err = conn.Read(rctx)
			if err != nil {
				break
			}
			var ev Event
			if json.Unmarshal(b, &ev) == nil && ev.T == EventError {
				t.Errorf("run %d: error event after a request deadline: %s", i, ev.Data)
			}
		}
		cancel()
		srv.Close()
		if status := websocket.CloseStatus(err); status != websocket.StatusServiceRestart {
			t.Fatalf("run %d: close after request deadline = %v (status %d), want service restart", i, err, status)
		}
	}
}
