package page

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/jfyne/live"
)

var testSocketIDRe = regexp.MustCompile(`<body[^>]* live-socket-id="([^"]+)"`)

func TestComponentBasicsAndRender(t *testing.T) {
	h := live.NewHandler()
	c, err := NewComponent("c1", h, nil)
	if err != nil {
		t.Fatalf("NewComponent error: %v", err)
	}
	if c.Event("click") != "c1--click" {
		t.Errorf("Event = %q, want c1--click", c.Event("click"))
	}
	c.State = "hello"
	if err := c.Register(c); err != nil {
		t.Fatal(err)
	}
	if err := c.Mount(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if got := c.String(); got != "hello" {
		t.Errorf("String() = %q, want hello", got)
	}

	// RenderFunc & Render helper.
	var buf bytes.Buffer
	if err := Render(c).Render(&buf); err != nil || buf.String() != "hello" {
		t.Errorf("Render = (%q, %v), want (hello, nil)", buf.String(), err)
	}

	// Config error returns nil component.
	bad, err := NewComponent("bad", h, nil, func(*Component) error { return errors.New("cfg fail") })
	if err == nil || bad != nil {
		t.Errorf("expected (nil, error), got (%v, %v)", bad, err)
	}

	// HTML valid, invalid template (no panic), and execution error.
	c.State = struct{ Name string }{Name: "world"}
	buf.Reset()
	if err := HTML(`<div live-click="{{Event "go"}}">{{.Name}}</div>`, c).Render(&buf); err != nil {
		t.Fatalf("HTML render error: %v", err)
	}
	if want := `<div live-click="c1--go">world</div>`; buf.String() != want {
		t.Errorf("HTML = %q, want %q", buf.String(), want)
	}

	if err := HTML(`{{`, c).Render(&buf); err == nil {
		t.Error("expected parse error for invalid template")
	}

	c.State = "not-a-struct"
	if err := HTML(`{{.Missing}}`, c).Render(&buf); err == nil {
		t.Error("expected execution error for missing field")
	}

	// String() reports render error.
	cErr, _ := NewComponent("ce", h, nil,
		WithRegister(func(*Component) error { return nil }),
		WithMount(func(context.Context, *Component) error { return nil }),
		WithRender(htmlFuncErr(errors.New("render boom"))),
	)
	if !strings.Contains(cErr.String(), "render boom") {
		t.Errorf("String() = %q, want render boom", cErr.String())
	}
}

func htmlFuncErr(err error) RenderHandler {
	return func(io.Writer, *Component) error {
		return err
	}
}

func TestInitErrorPaths(t *testing.T) {
	h := live.NewHandler()
	if _, err := Init(context.Background(), func() (*Component, error) {
		return nil, errors.New("construct fail")
	}); err == nil {
		t.Error("expected construct error")
	}
	if _, err := Init(context.Background(), func() (*Component, error) {
		return NewComponent("x", h, nil, WithRegister(func(*Component) error {
			return errors.New("reg fail")
		}))
	}); err == nil {
		t.Error("expected register error")
	}
	if _, err := Init(context.Background(), func() (*Component, error) {
		return NewComponent("x", h, nil, WithMount(func(context.Context, *Component) error {
			return errors.New("mount fail")
		}))
	}); err == nil {
		t.Error("expected mount error")
	}
	comp, err := Init(context.Background(), func() (*Component, error) {
		return NewComponent("ok", h, nil)
	})
	if err != nil || comp == nil {
		t.Fatalf("Init ok failed: %v", err)
	}
}

func TestNilSocketFallbackAndComponentErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h := live.NewHandler()
	c, _ := NewComponent("shared", h, nil)
	c.State = "init"
	c.HandleEvent("ev", func(_ context.Context, p live.Params) (any, error) {
		if p.String("fail") == "1" {
			return nil, errors.New("ev fail")
		}
		return "ev-" + p.String("v"), nil
	})
	c.HandleSelf("sv", func(_ context.Context, d any) (any, error) {
		if d == "fail" {
			return nil, errors.New("sv fail")
		}
		return d, nil
	})
	c.HandleParams(func(_ context.Context, p live.Params) (any, error) {
		if p.String("fail") == "1" {
			return nil, errors.New("pv fail")
		}
		return "pv-" + p.String("p"), nil
	})

	e := live.NewHttpHandler(ctx, h)
	s := live.NewSocket(ctx, e, "sock")

	// Fallback to "" registration works.
	if err := e.CallEvent(ctx, "shared--ev", s, live.Event{Data: []byte(`{"v":"ok"}`)}); err != nil {
		t.Fatal(err)
	}
	if c.State != "ev-ok" {
		t.Errorf("State = %v, want ev-ok", c.State)
	}
	if err := e.CallEvent(ctx, "shared--ev", s, live.Event{Data: []byte(`{"fail":"1"}`)}); err == nil {
		t.Error("expected event error")
	}
	if err := e.CallParams(ctx, s, live.Event{Data: []byte(`{"p":"hi"}`)}); err != nil {
		t.Fatal(err)
	}
	if c.State != "pv-hi" {
		t.Errorf("State = %v, want pv-hi", c.State)
	}
	if err := e.CallParams(ctx, s, live.Event{Data: []byte(`{"fail":"1"}`)}); err == nil {
		t.Error("expected params error")
	}
	if err := c.Self(ctx, s, "sv", "self-ok"); err != nil {
		t.Fatal(err)
	}
	// Trigger self error via engine directly (nil socket fallback).
	e.AddSocket(s)
	if err := c.Self(ctx, s, "sv", "fail"); err != nil {
		t.Fatal(err)
	}
	if c.State != "pv-hi" {
		t.Errorf("failed self mutated State to %v", c.State)
	}
}

func TestMultiClientIsolationAndDisconnectCleanup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var prevUnmountCalled atomic.Int32
	h := live.NewHandler(
		func(h *live.Handler) error {
			h.UnmountHandler = func(*live.Socket) error {
				prevUnmountCalled.Add(1)
				return nil
			}
			return nil
		},
		WithComponentMount(func(ctx context.Context, h *live.Handler, s *live.Socket) (*Component, error) {
			return NewComponent("app", h, s,
				WithRegister(func(c *Component) error {
					c.HandleEvent("set", func(_ context.Context, p live.Params) (any, error) {
						return p.String("val"), nil
					})
					c.HandleSelf("push", func(_ context.Context, d any) (any, error) {
						return d, nil
					})
					c.HandleParams(func(_ context.Context, p live.Params) (any, error) {
						if q := p.String("q"); q != "" {
							return "q=" + q, nil
						}
						return c.State, nil
					})
					return nil
				}),
				WithMount(func(_ context.Context, c *Component) error {
					c.State = "initial"
					return nil
				}),
				WithRender(htmlFunc("<html><body><p>{{.}}</p></body></html>")),
			)
		}),
		WithComponentRenderer(),
	)

	e := live.NewHttpHandler(ctx, h)
	srv := httptest.NewServer(e)
	defer srv.Close()

	dial := func() (*websocket.Conn, live.SocketID) {
		resp, err := http.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		buf := new(bytes.Buffer)
		_, _ = buf.ReadFrom(resp.Body)
		resp.Body.Close()
		m := testSocketIDRe.FindStringSubmatch(buf.String())
		if m == nil {
			t.Fatalf("missing socket id in %s", buf.String())
		}
		wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "?_psid=" + m[1]
		conn, _, err := websocket.Dial(t.Context(), wsURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		conn.SetReadLimit(-1)
		t.Cleanup(func() { _ = conn.CloseNow() })
		ev := readWS(t, conn)
		if ev.T != live.EventConnect {
			t.Fatalf("expected connect, got %q", ev.T)
		}
		return conn, live.SocketID(m[1])
	}

	c1, id1 := dial()
	c2, _ := dial()

	sendAndWait := func(conn *websocket.Conn, id int, typ string, payload map[string]string) string {
		t.Helper()
		d, _ := json.Marshal(payload)
		b, _ := json.Marshal(live.Event{T: typ, ID: id, Data: d})
		if err := conn.Write(t.Context(), websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		for {
			ev := readWS(t, conn)
			if ev.T == live.EventPatch {
				var patches []live.Patch
				_ = json.Unmarshal(ev.Data, &patches)
				for _, p := range patches {
					out.WriteString(p.HTML)
				}
			}
			if ev.T == live.EventAck && ev.ID == id {
				return out.String()
			}
		}
	}

	// Each client updates its own component instance without clobbering the other.
	if got := sendAndWait(c1, 1, "app--set", map[string]string{"val": "alice"}); !strings.Contains(got, "alice") {
		t.Errorf("c1 patch = %q, want alice", got)
	}
	if got := sendAndWait(c2, 1, "app--set", map[string]string{"val": "bob"}); !strings.Contains(got, "bob") {
		t.Errorf("c2 patch = %q, want bob", got)
	}

	// Params stay isolated per client.
	if got := sendAndWait(c1, 2, live.EventParams, map[string]string{"q": "one"}); !strings.Contains(got, "q=one") {
		t.Errorf("c1 params patch = %q, want q=one", got)
	}
	if got := sendAndWait(c2, 2, live.EventParams, map[string]string{"q": "two"}); !strings.Contains(got, "q=two") {
		t.Errorf("c2 params patch = %q, want q=two", got)
	}

	// Self events stay isolated per client.
	s1, err := e.GetSocket(id1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.Self(ctx, "app--push", "alice-self"); err != nil {
		t.Fatal(err)
	}
	if got := sendAndWait(c1, 3, "app--set", map[string]string{"val": "alice-2"}); !strings.Contains(got, "alice-self") {
		t.Errorf("expected alice-self patch before ack, got %q", got)
	}

	// Disconnect both clients and verify registry entries are cleaned up & prev UnmountHandler called.
	_ = c1.Close(websocket.StatusNormalClosure, "done")
	_ = c2.Close(websocket.StatusNormalClosure, "done")

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if prevUnmountCalled.Load() >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if prevUnmountCalled.Load() != 2 {
		t.Fatalf("prevUnmountCalled = %d, want 2", prevUnmountCalled.Load())
	}

	reg := getRegistry(h)
	reg.mu.RLock()
	eventsLen, selfsLen, paramsLen, paramIDsLen := len(reg.events), len(reg.selfs), len(reg.params), len(reg.paramIDs)
	reg.mu.RUnlock()
	if eventsLen != 0 || selfsLen != 0 || paramsLen != 0 || paramIDsLen != 0 {
		t.Errorf("registry leaked entries: events=%d selfs=%d params=%d paramIDs=%d", eventsLen, selfsLen, paramsLen, paramIDsLen)
	}
}

func TestWithComponentMountAndRendererErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Construct error.
	h1 := live.NewHandler(
		WithComponentMount(func(context.Context, *live.Handler, *live.Socket) (*Component, error) {
			return nil, errors.New("construct fail")
		}),
		WithComponentRenderer(),
	)
	e1 := live.NewHttpHandler(ctx, h1)
	rr := httptest.NewRecorder()
	e1.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("construct fail status = %d, want 500", rr.Code)
	}

	// Non-component assigns in renderer.
	h2 := live.NewHandler(WithComponentRenderer())
	e2 := live.NewHttpHandler(ctx, h2)
	rr = httptest.NewRecorder()
	e2.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("non-component status = %d, want 500", rr.Code)
	}

	// Register error on WS connect.
	h3 := live.NewHandler(
		WithComponentMount(func(_ context.Context, h *live.Handler, s *live.Socket) (*Component, error) {
			return NewComponent("r", h, s, WithRegister(func(*Component) error {
				return errors.New("reg fail")
			}))
		}),
		WithComponentRenderer(),
	)
	e3 := live.NewHttpHandler(ctx, h3)
	s3 := live.NewSocket(ctx, e3, "ws")
	if _, err := h3.MountHandler(ctx, s3); err == nil {
		t.Error("expected register error on connected socket")
	}

	// Mount error.
	h4 := live.NewHandler(
		WithComponentMount(func(_ context.Context, h *live.Handler, s *live.Socket) (*Component, error) {
			return NewComponent("m", h, s, WithMount(func(context.Context, *Component) error {
				return errors.New("mount fail")
			}))
		}),
		WithComponentRenderer(),
	)
	e4 := live.NewHttpHandler(ctx, h4)
	rr = httptest.NewRecorder()
	e4.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("mount fail status = %d, want 500", rr.Code)
	}

	// Render error.
	h5 := live.NewHandler(
		WithComponentMount(func(_ context.Context, h *live.Handler, s *live.Socket) (*Component, error) {
			return NewComponent("re", h, s, WithRender(htmlFuncErr(errors.New("render fail"))))
		}),
		WithComponentRenderer(),
	)
	e5 := live.NewHttpHandler(ctx, h5)
	rr = httptest.NewRecorder()
	e5.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("render fail status = %d, want 500", rr.Code)
	}
}

func htmlFunc(layout string) RenderHandler {
	return func(w io.Writer, c *Component) error {
		return HTML(layout, c).Render(w)
	}
}

func readWS(t *testing.T, conn *websocket.Conn) live.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, b, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ev live.Event
	if err := json.Unmarshal(b, &ev); err != nil {
		t.Fatal(err)
	}
	return ev
}
