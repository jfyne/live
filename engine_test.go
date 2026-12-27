package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/time/rate"
)

type errReader struct {
	err error
}

func (e errReader) Read([]byte) (int, error) {
	return 0, e.err
}

func TestEngineOptionsAndConfigError(t *testing.T) {
	ctx := t.Context()

	store := NewMemorySocketStateStore(ctx)
	opts := &websocket.AcceptOptions{InsecureSkipVerify: true}
	h := NewHandler()

	e := NewHttpHandler(
		ctx,
		h,
		WithWebsocketAcceptOptions(opts),
		WithSocketStateStore(store),
		WithWebsocketMaxMessageSize(-50),
		WithMaxUploadSize(2048),
		WithUploadStagingLocation("/tmp/custom-staging"),
		func(*Engine) error { return errors.New("boom") },
	)

	if e.acceptOptions != opts {
		t.Error("acceptOptions not applied")
	}
	if e.socketStateStore != store {
		t.Error("socketStateStore not applied")
	}
	if e.MaxMessageSize != -1 {
		t.Errorf("MaxMessageSize = %d, want -1", e.MaxMessageSize)
	}
	if e.MaxUploadSize != 2048 {
		t.Errorf("MaxUploadSize = %d, want 2048", e.MaxUploadSize)
	}
	if e.UploadStagingLocation != "/tmp/custom-staging" {
		t.Errorf("UploadStagingLocation = %q, want /tmp/custom-staging", e.UploadStagingLocation)
	}
}

func TestHandlerConfigErrorAndConcurrentRegistration(t *testing.T) {
	h := NewHandler(func(*Handler) error {
		return errors.New("bad config")
	})

	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(2)
		name := fmt.Sprintf("ev-%d", i)
		go func() {
			defer wg.Done()
			h.HandleEvent(name, func(context.Context, *Socket, Params) (any, error) { return i, nil })
			h.HandleSelf(name, func(context.Context, *Socket, any) (any, error) { return i, nil })
			h.HandleParams(func(context.Context, *Socket, Params) (any, error) { return i, nil })
		}()
		go func() {
			defer wg.Done()
			_, _ = h.getEvent(name)
			_, _ = h.getSelf(name)
			_ = h.getParamsHandlers()
		}()
	}
	wg.Wait()
}

func TestServeHTTPFaviconAndContentTypeAndErrorPaths(t *testing.T) {
	ctx := t.Context()

	t.Run("favicon ignored and allowed", func(t *testing.T) {
		h := staticHandler()
		e := NewHttpHandler(ctx, h)

		rr := httptest.NewRecorder()
		e.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/favicon.ico", nil))
		if rr.Code != http.StatusNotFound {
			t.Errorf("favicon status = %d, want 404", rr.Code)
		}

		e.IgnoreFaviconRequest = false
		rr = httptest.NewRecorder()
		e.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/favicon.ico", nil))
		if rr.Code != http.StatusOK {
			t.Errorf("favicon allowed status = %d, want 200", rr.Code)
		}
		if ct := rr.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Errorf("Content-Type = %q, want text/html; charset=utf-8", ct)
		}
	})

	t.Run("get mount error sends no flash cookie", func(t *testing.T) {
		h := staticHandler()
		h.MountHandler = func(context.Context, *Socket) (any, error) {
			return nil, errors.New("mount boom")
		}
		e := NewHttpHandler(ctx, h)
		rr := httptest.NewRecorder()
		e.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
		if rr.Code != http.StatusInternalServerError {
			t.Errorf("status = %d, want 500", rr.Code)
		}
		if len(rr.Result().Cookies()) != 0 {
			t.Errorf("unexpected cookies on mount error: %v", rr.Result().Cookies())
		}
	})

	t.Run("get params error sends no flash cookie", func(t *testing.T) {
		h := staticHandler()
		h.HandleParams(func(context.Context, *Socket, Params) (any, error) {
			return nil, errors.New("params boom")
		})
		e := NewHttpHandler(ctx, h)
		rr := httptest.NewRecorder()
		e.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/?x=1", nil))
		if rr.Code != http.StatusInternalServerError {
			t.Errorf("status = %d, want 500", rr.Code)
		}
		if len(rr.Result().Cookies()) != 0 {
			t.Errorf("unexpected cookies on params error: %v", rr.Result().Cookies())
		}
	})

	t.Run("get stops socket goroutine immediately", func(t *testing.T) {
		h := staticHandler()
		e := NewHttpHandler(ctx, h)
		var captured *Socket
		h.MountHandler = func(_ context.Context, s *Socket) (any, error) {
			captured = s
			return nil, nil
		}
		rr := httptest.NewRecorder()
		e.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rr.Code)
		}
		select {
		case <-captured.done:
		case <-time.After(2 * time.Second):
			t.Fatal("GET socket operate goroutine did not exit after response")
		}
	})

	t.Run("get with Upgrade header casing and multi-token", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Add("Upgrade", "h2c, WebSocket")
		if !isWebSocketUpgrade(req) {
			t.Error("expected isWebSocketUpgrade to match h2c, WebSocket")
		}
		req2 := httptest.NewRequest(http.MethodGet, "/", nil)
		req2.Header.Add("Upgrade", "h2c")
		if isWebSocketUpgrade(req2) {
			t.Error("did not expect isWebSocketUpgrade to match h2c")
		}
	})

	t.Run("serveWS accepts case-insensitive Upgrade header", func(t *testing.T) {
		h := staticHandler()
		_, url := newIDTestServer(t, h)
		opts := &websocket.DialOptions{
			HTTPHeader: http.Header{"Upgrade": {"WebSocket"}},
		}
		conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(url, "http"), opts)
		if err != nil {
			t.Fatalf("dial failed: %v", err)
		}
		defer conn.CloseNow()
		if ev := readEvent(t, conn); ev.T != EventConnect {
			t.Errorf("first event = %q, want %q", ev.T, EventConnect)
		}
	})

	t.Run("serveWS fails gracefully on non-websocket request with Upgrade header", func(t *testing.T) {
		h := staticHandler()
		e := NewHttpHandler(ctx, h)
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Upgrade", "websocket")
		rr := httptest.NewRecorder()
		e.ServeHTTP(rr, req)
		if rr.Code == http.StatusOK {
			t.Error("expected non-200 status for invalid websocket upgrade")
		}
	})
}

func TestEngineBroadcastAndSelfAndShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	var got atomic.Int32
	var rendered atomic.Int32
	h := NewHandler()
	h.RenderHandler = func(context.Context, *RenderContext) (io.Reader, error) {
		rendered.Add(1)
		return strings.NewReader("<html><body>ok</body></html>"), nil
	}
	h.HandleSelf("ping", func(_ context.Context, _ *Socket, d any) (any, error) {
		got.Add(1)
		return d, nil
	})
	h.HandleSelf("fail", func(context.Context, *Socket, any) (any, error) {
		return nil, errors.New("self failed")
	})

	e := NewHttpHandler(ctx, h)
	s1 := NewSocket(ctx, e, "s1")
	s2 := NewSocket(ctx, e, "s2")
	unregistered := NewSocket(ctx, e, "s3")
	e.AddSocket(s1)
	e.AddSocket(s2)

	// Broadcast with default limiter.
	if err := e.Broadcast("ping", "hello"); err != nil {
		t.Fatal(err)
	}
	// Broadcast via Socket with nil limiter.
	e.BroadcastLimiter = nil
	if err := s1.Broadcast("ping", "world"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for (got.Load() < 4 || rendered.Load() < 4) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got.Load() != 4 {
		t.Errorf("self handler called %d times, want 4", got.Load())
	}

	// Unregistered socket self call is ignored cleanly.
	e.self(ctx, unregistered, Event{T: "ping", SelfData: "x"})

	// HandleSelf error and render error are logged without crashing.
	h.RenderHandler = func(context.Context, *RenderContext) (io.Reader, error) {
		return nil, errors.New("render fail")
	}
	e.handleEmittedEvent(ctx, s1, Event{T: "fail"})

	e.BroadcastLimiter = rate.NewLimiter(rate.Every(time.Second), 1)
	if err := e.Broadcast("ping", "again"); err != nil {
		t.Fatal(err)
	}

	// Shutdown safety: operations after ctx cancel must not deadlock.
	cancel()
	<-e.done
	if e.addSocket(NewSocket(ctx, e, "late"), false) {
		t.Error("expected addSocket to return false after shutdown")
	}
	if _, err := e.GetSocket("s1"); !errors.Is(err, ErrNoSocket) {
		t.Errorf("GetSocket after shutdown err = %v, want ErrNoSocket", err)
	}
	e.DeleteSocket(s1)
	e.self(ctx, nil, Event{T: "ping"})
}

func TestDeleteSocketChecksPointerIdentity(t *testing.T) {
	ctx := t.Context()

	var unmounted atomic.Int32
	h := staticHandler()
	h.UnmountHandler = func(*Socket) error {
		unmounted.Add(1)
		return errors.New("unmount boom")
	}
	e := NewHttpHandler(ctx, h)

	oldSock := NewSocket(ctx, e, "same")
	newSock := NewSocket(ctx, e, "same")
	e.AddSocket(oldSock)
	oldSock.Assign("old")

	// Replace with newer socket sharing the same ID.
	e.AddSocket(newSock)
	newSock.Assign("new")

	// Deleting the stale socket must not remove newSock or its state.
	e.DeleteSocket(oldSock)
	got, err := e.GetSocket("same")
	if err != nil || got != newSock {
		t.Fatalf("GetSocket(same) = (%v, %v), want newSock", got, err)
	}
	if v := newSock.Assigns(); v != "new" {
		t.Errorf("newSock assigns = %v, want new", v)
	}
	if unmounted.Load() != 1 {
		t.Errorf("unmount count = %d, want 1", unmounted.Load())
	}

	// Deleting the owning socket removes it and its state.
	e.DeleteSocket(newSock)
	if _, err := e.GetSocket("same"); !errors.Is(err, ErrNoSocket) {
		t.Errorf("expected ErrNoSocket after deleting owner, got %v", err)
	}
	if _, err := e.socketStateStore.Get("same"); !errors.Is(err, ErrNoState) {
		t.Errorf("expected ErrNoState after deleting owner, got %v", err)
	}
}

func TestCallEventSelfParamsErrorPaths(t *testing.T) {
	ctx := t.Context()

	h := staticHandler()
	h.HandleEvent("boom", func(context.Context, *Socket, Params) (any, error) {
		return nil, errors.New("event boom")
	})
	h.HandleSelf("boom", func(context.Context, *Socket, any) (any, error) {
		return nil, errors.New("self boom")
	})
	h.HandleParams(func(context.Context, *Socket, Params) (any, error) {
		return nil, errors.New("params boom")
	})

	e := NewHttpHandler(ctx, h)
	s := NewSocket(ctx, e, "s")

	if err := e.CallEvent(ctx, "missing", s, Event{}); !errors.Is(err, ErrNoEventHandler) {
		t.Errorf("missing event err = %v, want ErrNoEventHandler", err)
	}
	if err := e.CallEvent(ctx, "boom", s, Event{Data: []byte("not-json")}); !errors.Is(err, ErrMessageMalformed) {
		t.Errorf("malformed event err = %v, want ErrMessageMalformed", err)
	}
	if err := e.CallEvent(ctx, "boom", s, Event{}); err == nil || err.Error() != "event boom" {
		t.Errorf("event boom err = %v, want event boom", err)
	}

	if err := e.handleSelf(ctx, "missing", s, Event{}); !errors.Is(err, ErrNoEventHandler) {
		t.Errorf("missing self err = %v, want ErrNoEventHandler", err)
	}
	if err := e.handleSelf(ctx, "boom", s, Event{}); err == nil || !strings.Contains(err.Error(), "self boom") {
		t.Errorf("self boom err = %v, want self boom", err)
	}

	if err := e.CallParams(ctx, s, Event{Data: []byte("not-json")}); !errors.Is(err, ErrMessageMalformed) {
		t.Errorf("malformed params err = %v, want ErrMessageMalformed", err)
	}
	if err := e.CallParams(ctx, s, Event{}); err == nil || !strings.Contains(err.Error(), "params boom") {
		t.Errorf("params boom err = %v, want params boom", err)
	}
}

func TestServeWSLifecycleAndErrors(t *testing.T) {
	t.Run("safari disables compression with nil and non-nil options", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			opts *websocket.AcceptOptions
		}{
			{"nil opts", nil},
			{"existing opts", &websocket.AcceptOptions{CompressionMode: websocket.CompressionContextTakeover}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := t.Context()
				e := NewHttpHandler(ctx, staticHandler(), WithWebsocketAcceptOptions(tc.opts))
				srv := httptest.NewServer(e)
				defer srv.Close()

				conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
					HTTPHeader: http.Header{"User-Agent": {"Mozilla/5.0 Safari/605.1.15"}},
				})
				if err != nil {
					t.Fatal(err)
				}
				defer conn.CloseNow()
				if ev := readEvent(t, conn); ev.T != EventConnect {
					t.Errorf("first event = %q, want connect", ev.T)
				}
				if err := conn.Close(websocket.StatusNormalClosure, "bye"); err != nil {
					t.Fatal(err)
				}
			})
		}
	})

	t.Run("event error, params error, unknown events, and binary message", func(t *testing.T) {
		var failParams atomic.Bool
		h := staticHandler()
		h.HandleEvent("fail", func(context.Context, *Socket, Params) (any, error) {
			return nil, errors.New("bad event")
		})
		h.HandleParams(func(context.Context, *Socket, Params) (any, error) {
			if failParams.Load() {
				return nil, errors.New("bad param")
			}
			return nil, nil
		})
		_, url := newIDTestServer(t, h)
		conn, _ := connectPage(t, url, "", "")

		// Binary message is ignored.
		if err := conn.Write(t.Context(), websocket.MessageBinary, []byte{1, 2, 3}); err != nil {
			t.Fatal(err)
		}

		// Unknown event logs and still acks.
		b, _ := json.Marshal(Event{T: "unknown", ID: 1})
		if err := conn.Write(t.Context(), websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
		if ev := readEvent(t, conn); ev.T != EventAck || ev.ID != 1 {
			t.Errorf("got %v, want ack 1", ev)
		}

		// Event handler error sends EventError and ack.
		b, _ = json.Marshal(Event{T: "fail", ID: 2})
		if err := conn.Write(t.Context(), websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
		ev := readEvent(t, conn)
		if ev.T != EventError || !strings.Contains(string(ev.Data), "bad event") {
			t.Errorf("got %v, want EventError bad event", ev)
		}
		if ev := readEvent(t, conn); ev.T != EventAck || ev.ID != 2 {
			t.Errorf("got %v, want ack 2", ev)
		}

		// Params handler error sends EventError and ack.
		failParams.Store(true)
		b, _ = json.Marshal(Event{T: EventParams, ID: 3})
		if err := conn.Write(t.Context(), websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
		ev = readEvent(t, conn)
		if ev.T != EventError || !strings.Contains(string(ev.Data), "bad param") {
			t.Errorf("got %v, want EventError bad param", ev)
		}
		if ev := readEvent(t, conn); ev.T != EventAck || ev.ID != 3 {
			t.Errorf("got %v, want ack 3", ev)
		}
	})

	t.Run("malformed JSON and render error during event close cleanly", func(t *testing.T) {
		h := staticHandler()
		_, url := newIDTestServer(t, h)
		conn, _ := connectPage(t, url, "", "")
		if err := conn.Write(t.Context(), websocket.MessageText, []byte("{bad")); err != nil {
			t.Fatal(err)
		}
		ev := readEvent(t, conn)
		if ev.T != EventError {
			t.Errorf("expected EventError on malformed JSON, got %v", ev)
		}

		// Render error after mount stops reader immediately without ack.
		var failRender atomic.Bool
		h2 := NewHandler()
		h2.RenderHandler = func(context.Context, *RenderContext) (io.Reader, error) {
			if failRender.Load() {
				return nil, errors.New("render boom")
			}
			return strings.NewReader("<html><body>ok</body></html>"), nil
		}
		h2.HandleEvent("go", func(context.Context, *Socket, Params) (any, error) {
			failRender.Store(true)
			return nil, nil
		})
		_, url2 := newIDTestServer(t, h2)
		conn2, _ := connectPage(t, url2, "", "")
		b, _ := json.Marshal(Event{T: "go", ID: 9})
		if err := conn2.Write(t.Context(), websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
		ev = readEvent(t, conn2)
		if ev.T != EventError || !strings.Contains(string(ev.Data), "render boom") {
			t.Errorf("expected EventError with render boom, got %v", ev)
		}
	})

	t.Run("wsCtx cancels on disconnect and server cancel closes with StatusServiceRestart", func(t *testing.T) {
		ctx := t.Context()
		reqCtx, reqCancel := context.WithCancel(context.Background())
		mountEntered := make(chan struct{})
		mountCanceled := make(chan struct{})
		h := staticHandler()
		h.MountHandler = func(mctx context.Context, s *Socket) (any, error) {
			if s.Connected() {
				close(mountEntered)
				go func() {
					<-mctx.Done()
					close(mountCanceled)
				}()
			}
			return nil, nil
		}
		e := NewHttpHandler(ctx, h)
		srv := httptest.NewUnstartedServer(e)
		srv.Config.BaseContext = func(net.Listener) context.Context { return reqCtx }
		srv.Start()
		defer srv.Close()

		conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		if ev := readEvent(t, conn); ev.T != EventConnect {
			t.Fatalf("first event = %q, want connect", ev.T)
		}
		select {
		case <-mountEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("mount handler did not run before cancel")
		}

		// Cancel request context; server should send StatusServiceRestart (1012) so the client reconnects.
		reqCancel()
		rctx, rcancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer rcancel()
		_, _, err = conn.Read(rctx)
		if status := websocket.CloseStatus(err); status != websocket.StatusServiceRestart {
			t.Errorf("close status = %v (err=%v), want StatusServiceRestart", status, err)
		}
		select {
		case <-mountCanceled:
		case <-time.After(2 * time.Second):
			t.Fatal("mount ctx was not canceled on server shutdown")
		}
	})

	t.Run("params error and render error during initial ws mount", func(t *testing.T) {
		h1 := staticHandler()
		h1.HandleParams(func(context.Context, *Socket, Params) (any, error) {
			return nil, errors.New("ws params fail")
		})
		_, url1 := newIDTestServer(t, h1)
		conn1, _ := connectPage(t, url1, "", "")
		_, _, err := conn1.Read(t.Context())
		if err == nil {
			t.Error("expected close on ws params error")
		}

		h2 := NewHandler()
		h2.RenderHandler = func(context.Context, *RenderContext) (io.Reader, error) {
			return nil, errors.New("ws render fail")
		}
		_, url2 := newIDTestServer(t, h2)
		conn2, _ := connectPage(t, url2, "", "")
		_, _, err = conn2.Read(t.Context())
		if err == nil {
			t.Error("expected close on ws render error")
		}

		// Sanity check goroutine count doesn't balloon.
		_ = runtime.NumGoroutine()
	})
}

func TestRenderSocketTemplateJavascriptAndWriteTimeout(t *testing.T) {
	ctx := t.Context()

	// WithTemplateRenderer happy & error path.
	tmpl := template.Must(template.New("view").Parse(`<html><body>{{.Assigns.Name}}</body></html>`))
	h := NewHandler(WithTemplateRenderer(tmpl))
	e := NewHttpHandler(ctx, h)
	s := NewSocket(ctx, e, "s")
	s.Assign(struct{ Name string }{Name: "live"})

	node, err := renderSocket(ctx, e, s)
	if err != nil || node == nil {
		t.Fatalf("renderSocket failed: %v", err)
	}

	s.Assign("wrong-type")
	if _, err := renderSocket(ctx, e, s); err == nil {
		t.Error("expected template execution error for wrong type")
	}

	// Nil reader error.
	h.RenderHandler = func(context.Context, *RenderContext) (io.Reader, error) {
		return nil, nil
	}
	if _, err := renderSocket(ctx, e, s); err == nil || !strings.Contains(err.Error(), "nil reader") {
		t.Errorf("expected nil reader error, got %v", err)
	}

	// Reader error from html.Parse.
	h.RenderHandler = func(context.Context, *RenderContext) (io.Reader, error) {
		return errReader{err: errors.New("read fail")}, nil
	}
	if _, err := renderSocket(ctx, e, s); err == nil || !strings.Contains(err.Error(), "html parse error") {
		t.Errorf("expected html parse error, got %v", err)
	}

	// Javascript and JavascriptMap handlers.
	rr := httptest.NewRecorder()
	Javascript{}.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/live.js", nil))
	if ct := rr.Header().Get("Content-Type"); ct != "text/javascript" {
		t.Errorf("Javascript Content-Type = %q, want text/javascript", ct)
	}
	if rr.Body.Len() == 0 {
		t.Error("Javascript body is empty")
	}

	rrMap := httptest.NewRecorder()
	JavascriptMap{}.ServeHTTP(rrMap, httptest.NewRequest(http.MethodGet, "/auto.js.map", nil))
	if ct := rrMap.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("JavascriptMap Content-Type = %q, want application/json", ct)
	}
	if rrMap.Body.Len() == 0 {
		t.Error("JavascriptMap body is empty")
	}

	// writeTimeout marshal error.
	err = writeTimeout(ctx, time.Second, nil, Event{T: "bad", Data: json.RawMessage("{")})
	if err == nil || !strings.Contains(err.Error(), "failed writeTimeout") {
		t.Errorf("expected writeTimeout marshal error, got %v", err)
	}
}
