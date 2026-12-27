package page

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/coder/websocket"

	"github.com/jfyne/live"
)

var testSocketIDRe = regexp.MustCompile(`<body[^>]* live-socket-id="([^"]+)"`)

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func dialWS(t *testing.T, baseURL, query string) (*websocket.Conn, live.SocketID) {
	t.Helper()
	resp, err := http.Get(baseURL + query)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	m := testSocketIDRe.FindStringSubmatch(string(body))
	if m == nil {
		t.Fatalf("missing live-socket-id in %s", body)
	}
	sep := "?"
	if strings.Contains(query, "?") {
		sep = "&"
	}
	wsURL := "ws" + strings.TrimPrefix(baseURL, "http") + query + sep + "_psid=" + m[1]
	conn, _, err := websocket.Dial(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetReadLimit(-1)
	t.Cleanup(func() { _ = conn.CloseNow() })
	ev := readWS(t, conn)
	if ev.T != live.EventConnect {
		t.Fatalf("first event = %q, want %q", ev.T, live.EventConnect)
	}
	return conn, live.SocketID(m[1])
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

func sendAndWait(t *testing.T, conn *websocket.Conn, id int, typ string, payload map[string]string) string {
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

func handlerMapLen(h *live.Handler, field string) int {
	v := reflect.ValueOf(h).Elem().FieldByName(field)
	return reflect.NewAt(v.Type(), unsafe.Pointer(v.UnsafeAddr())).Elem().Len()
}

func TestConstructorValidation(t *testing.T) {
	if _, err := New[string](""); !errors.Is(err, ErrInvalidComponentID) {
		t.Errorf("empty id err = %v, want ErrInvalidComponentID", err)
	}
	if _, err := New[string]("a--b"); !errors.Is(err, ErrInvalidComponentID) {
		t.Errorf("separator id err = %v, want ErrInvalidComponentID", err)
	}
	if _, err := New[string]("ok", nil); err == nil {
		t.Error("expected error for nil option")
	}
	if _, err := New[string]("ok", WithHTML[string]("{{")); err == nil {
		t.Error("expected parse error for invalid WithHTML")
	}
	if _, err := New[string]("ok", WithTemplate[string](nil)); err == nil {
		t.Error("expected error for nil template")
	}
	if _, err := New[string]("ok", WithMount[string](nil)); err == nil {
		t.Error("expected error for nil mount")
	}
	if _, err := New[string]("ok", WithUnmount[string](nil)); err == nil {
		t.Error("expected error for nil unmount")
	}
	if _, err := New[string]("ok", WithEvent[string]("", func(context.Context, *Context[string], live.Params) error { return nil })); err == nil {
		t.Error("expected error for empty event name")
	}
	if _, err := New[string]("ok", WithEvent[string]("x", nil)); err == nil {
		t.Error("expected error for nil event handler")
	}
	if _, err := New[string]("ok", WithSelf[string]("x", nil)); err == nil {
		t.Error("expected error for nil self handler")
	}
	if _, err := New[string]("ok", WithBroadcast[string]("x", nil)); err == nil {
		t.Error("expected error for nil broadcast handler")
	}
	if _, err := New[string]("ok", WithParams[string](nil)); err == nil {
		t.Error("expected error for nil params handler")
	}
	if _, err := New[string]("ok", WithRender[string](nil)); err == nil {
		t.Error("expected error for nil render handler")
	}
	if err := WithRoot(nil)(live.NewHandler()); err == nil {
		t.Error("expected error for nil RootConstructor")
	}

	// Missing renderer returns ErrNoRenderer instead of writing unescaped state.
	c, err := New[string]("norender", WithState("<script>alert(1)</script>"))
	if err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	if err := c.render(&buf, nil); !errors.Is(err, live.ErrNoRenderer) {
		t.Errorf("render without renderer err = %v, want ErrNoRenderer", err)
	}
}

func TestMultiClientIsolationSSRParamsAndUnmountCoexistence(t *testing.T) {
	ctx := t.Context()

	var mu sync.Mutex
	var unmounts []string
	recordUnmount := func(name string) {
		mu.Lock()
		unmounts = append(unmounts, name)
		mu.Unlock()
	}

	h := live.NewHandler(
		WithRoot(func(_ context.Context, _ *live.Socket) (AnyComponent, error) {
			return New[string]("app",
				WithState("initial"),
				WithEvent("set", func(_ context.Context, c *Context[string], p live.Params) error {
					c.Set(p.String("val"))
					return nil
				}),
				WithSelfPayload("push", func(_ context.Context, c *Context[string], val string) error {
					c.Set(val)
					return nil
				}),
				WithParams(func(_ context.Context, c *Context[string], p live.Params) error {
					if q := p.String("q"); q != "" {
						c.Set("q=" + q)
					}
					return nil
				}),
				WithUnmount(func(*Context[string]) error {
					recordUnmount("root-unmount")
					return nil
				}),
				WithHTML[string](`<html><body><p>{{.State}}</p></body></html>`),
			)
		}),
	)
	// Setting UnmountHandler after WithRoot must NOT break component unmount.
	h.UnmountHandler = func(*live.Socket) error {
		recordUnmount("custom-unmount")
		return nil
	}

	e := live.NewHttpHandler(ctx, h)
	srv := httptest.NewServer(e)
	defer srv.Close()

	// SSR GET applies WithParams immediately.
	resp, err := http.Get(srv.URL + "/?q=ssr")
	if err != nil {
		t.Fatal(err)
	}
	ssrBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(ssrBody), ">q=ssr</p>") {
		t.Fatalf("SSR body = %s, want >q=ssr</p>", ssrBody)
	}

	c1, id1 := dialWS(t, srv.URL, "")
	c2, _ := dialWS(t, srv.URL, "")

	if got := sendAndWait(t, c1, 1, "app--set", map[string]string{"val": "alice"}); !strings.Contains(got, "alice") {
		t.Errorf("c1 patch = %q, want alice", got)
	}
	if got := sendAndWait(t, c2, 1, "app--set", map[string]string{"val": "bob"}); !strings.Contains(got, "bob") {
		t.Errorf("c2 patch = %q, want bob", got)
	}
	if got := sendAndWait(t, c1, 2, live.EventParams, map[string]string{"q": "one"}); !strings.Contains(got, "q=one") {
		t.Errorf("c1 params patch = %q, want q=one", got)
	}
	if got := sendAndWait(t, c2, 2, live.EventParams, map[string]string{"q": "two"}); !strings.Contains(got, "q=two") {
		t.Errorf("c2 params patch = %q, want q=two", got)
	}

	s1, err := e.GetSocket(id1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.Self(ctx, "app--push", "alice-self"); err != nil {
		t.Fatal(err)
	}
	if got := sendAndWait(t, c1, 3, "app--set", map[string]string{"val": "alice-2"}); !strings.Contains(got, "alice-self") {
		t.Errorf("expected alice-self patch, got %q", got)
	}

	_ = c1.Close(websocket.StatusNormalClosure, "done")
	_ = c2.Close(websocket.StatusNormalClosure, "done")

	waitFor(t, "both custom and root unmount hooks to run", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(unmounts) == 4
	})
}

func TestChildLifecycleRollbackBroadcastAndComposition(t *testing.T) {
	ctx := t.Context()

	var orderMu sync.Mutex
	var lifecycle []string
	record := func(s string) {
		orderMu.Lock()
		lifecycle = append(lifecycle, s)
		orderMu.Unlock()
	}

	childGoCanceled := make(chan struct{}, 2)
	grandchildGoCanceled := make(chan struct{}, 2)

	makeGrandchild := func(id string) (*Component[string], error) {
		return New[string](id,
			WithMount(func(_ context.Context, c *Context[string]) (string, error) {
				c.Go(func(gctx context.Context) {
					<-gctx.Done()
					grandchildGoCanceled <- struct{}{}
				})
				return "gc:" + id, nil
			}),
			WithUnmount(func(*Context[string]) error {
				record("unmount:" + id)
				return nil
			}),
			WithBroadcastPayload("news", func(_ context.Context, c *Context[string], headline string) error {
				c.Set("news:" + headline)
				return nil
			}),
			WithHTML[string](`<em>{{.State}}</em>`),
		)
	}

	customTmpl := template.Must(template.New("parent").Funcs(template.FuncMap{
		"shout": strings.ToUpper,
	}).Parse(`<html><body><h1>{{shout .State.Title}}</h1><div id="kids">{{range .State.Kids}}{{$.Render .}}{{end}}</div><div id="up">{{len .Uploads}}</div></body></html>`))

	type parentState struct {
		Title string
		Kids  []AnyComponent
		Count int
	}

	var rootComp *Component[parentState]
	var childComp *Component[string]

	h := live.NewHandler(
		WithRoot(func(_ context.Context, s *live.Socket) (AnyComponent, error) {
			if s != nil {
				s.AllowUploads(&live.UploadConfig{Name: "doc", MaxFiles: 1, MaxSize: 1024})
			}
			var err error
			rootComp, err = New[parentState]("root",
				WithMount(func(_ context.Context, c *Context[parentState]) (parentState, error) {
					var kids []AnyComponent
					ch, err := New[string]("child-1",
						WithMount(func(_ context.Context, cc *Context[string]) (string, error) {
							gc, err := makeGrandchild("gc-1")
							if err != nil {
								return "", err
							}
							if err := cc.Mount(gc); err != nil {
								return "", err
							}
							// Duplicate ID rejected.
							dup, _ := makeGrandchild("gc-1")
							if err := cc.Mount(dup); !errors.Is(err, ErrDuplicateComponentID) {
								return "", fmt.Errorf("expected duplicate error, got %v", err)
							}
							cc.Go(func(gctx context.Context) {
								<-gctx.Done()
								childGoCanceled <- struct{}{}
							})
							return "child-ok", nil
						}),
						WithUnmount(func(*Context[string]) error {
							record("unmount:child-1")
							return nil
						}),
						WithSelfPayload("cmd", func(_ context.Context, cc *Context[string], v string) error {
							cc.Set(v)
							return nil
						}),
						WithHTML[string](`<section data-up="{{len .Uploads}}">{{.State}}</section>`),
					)
					if err != nil {
						return parentState{}, err
					}
					if err := c.Mount(ch); err != nil {
						return parentState{}, err
					}
					childComp = ch
					kids = append(kids, ch)

					// Rollback test: failing child mount rolls back its own grandchild cleanly.
					failing, _ := New[string]("failing",
						WithMount(func(_ context.Context, fc *Context[string]) (string, error) {
							gc2, _ := makeGrandchild("gc-rollback")
							if err := fc.Mount(gc2); err != nil {
								return "", err
							}
							return "", errors.New("mount failed")
						}),
					)
					if err := c.Mount(failing); err == nil {
						return parentState{}, errors.New("expected failing child error")
					}

					return parentState{Title: "hello", Kids: kids}, nil
				}),
				WithEvent("add-dynamic", func(_ context.Context, c *Context[parentState], p live.Params) error {
					id := p.String("id")
					dyn, err := New[string](id, WithState("dyn"), WithHTML[string](`<b>{{.State}}</b>`))
					if err != nil {
						return err
					}
					if err := c.Mount(dyn); err != nil {
						return err
					}
					if err := c.Unmount(dyn); err != nil {
						return err
					}
					// Re-mount after unmount succeeds.
					if err := c.Mount(dyn); err != nil {
						return err
					}
					return c.UnmountID(id)
				}),
				WithEvent("send-child", func(ectx context.Context, c *Context[parentState], p live.Params) error {
					return c.Send(ectx, childComp, "cmd", p.String("val"))
				}),
				WithEvent("drop-child", func(_ context.Context, c *Context[parentState], _ live.Params) error {
					if err := c.UnmountID("child-1"); err != nil {
						return err
					}
					c.Update(func(st *parentState) {
						st.Kids = nil
					})
					return nil
				}),
				WithEvent("inc", func(_ context.Context, c *Context[parentState], _ live.Params) error {
					c.Update(func(st *parentState) { st.Count++ })
					return nil
				}),
				WithBroadcast("bcast-inc", func(_ context.Context, c *Context[parentState], _ any) error {
					c.Update(func(st *parentState) { st.Count++ })
					return nil
				}),
				WithTemplate[parentState](customTmpl),
			)
			return rootComp, err
		}),
	)

	e := live.NewHttpHandler(ctx, h)
	srv := httptest.NewServer(e)
	defer srv.Close()

	// HTTP GET without WS does not leak goroutines.
	baseline := runtime.NumGoroutine()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	getBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(getBody), ">HELLO</h1>") || !strings.Contains(string(getBody), `data-up="0"`) || !strings.Contains(string(getBody), ">child-ok</section>") {
		t.Fatalf("unexpected nested html/template body: %s", getBody)
	}
	// Failing child's grandchild was rolled back.
	orderMu.Lock()
	if strings.Join(lifecycle, ",") != "unmount:gc-rollback" {
		t.Errorf("rollback lifecycle = %v, want [unmount:gc-rollback]", lifecycle)
	}
	lifecycle = nil
	orderMu.Unlock()

	conn, sockID := dialWS(t, srv.URL, "")
	sock, err := e.GetSocket(sockID)
	if err != nil {
		t.Fatal(err)
	}
	// Wait for GET+WS mounts to finish rolling back the failing child's grandchild.
	waitFor(t, "GET+WS rollback lifecycle", func() bool {
		orderMu.Lock()
		defer orderMu.Unlock()
		return len(lifecycle) == 2
	})
	orderMu.Lock()
	if strings.Join(lifecycle, ",") != "unmount:gc-rollback,unmount:gc-rollback" {
		t.Errorf("WS rollback lifecycle = %v, want two unmount:gc-rollback entries", lifecycle)
	}
	lifecycle = nil
	orderMu.Unlock()

	// Send synchronously to child.
	if got := sendAndWait(t, conn, 1, "root--send-child", map[string]string{"val": "updated"}); !strings.Contains(got, "updated") {
		t.Errorf("send-child patch = %q, want updated", got)
	}

	// Dynamic mount/unmount cycles must not grow live.Handler maps.
	beforeEvents := handlerMapLen(h, "eventHandlers")
	beforeSelfs := handlerMapLen(h, "selfHandlers")
	for i := range 50 {
		sendAndWait(t, conn, i+2, "root--add-dynamic", map[string]string{"id": fmt.Sprintf("dyn-%d", i)})
	}
	if got := handlerMapLen(h, "eventHandlers"); got != beforeEvents {
		t.Errorf("eventHandlers grew from %d to %d", beforeEvents, got)
	}
	if got := handlerMapLen(h, "selfHandlers"); got != beforeSelfs {
		t.Errorf("selfHandlers grew from %d to %d", beforeSelfs, got)
	}

	// Concurrent Event + Broadcast + Render under -race with zero lost updates.
	e.BroadcastLimiter = nil
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := range 10 {
			b, _ := json.Marshal(live.Event{T: "root--inc", ID: 100 + i})
			if err := conn.Write(t.Context(), websocket.MessageText, b); err != nil {
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 10 {
			_ = e.Broadcast("bcast-inc", nil)
		}
	}()
	go func() {
		defer wg.Done()
		for range 10 {
			_ = sock.Render(t.Context())
		}
	}()
	wg.Wait()
	waitFor(t, "all 20 increments", func() bool {
		return rootComp.State().Count == 20
	})

	// Broadcast reaches mounted grandchild.
	if err := e.Broadcast("news", "launch"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "grandchild receives broadcast", func() bool {
		p := sock.Assigns().(*Page)
		return p.components["gc-1"].(*Component[string]).State() == "news:launch"
	})

	// Uploads propagate to nested child components.
	var body strings.Builder
	var buf []byte
	{
		var mb strings.Builder
		mw := multipart.NewWriter(&mb)
		fw, _ := mw.CreateFormFile("doc", "a.txt")
		_, _ = io.WriteString(fw, "hello")
		_ = mw.Close()
		buf = []byte(mb.String())
		body.WriteString(mw.FormDataContentType())
	}
	req := httptest.NewRequest(http.MethodPost, srv.URL+"/?_psid="+string(sockID), strings.NewReader(string(buf)))
	req.RequestURI = ""
	req.Header.Set("Content-Type", body.String())
	if _, err := http.DefaultClient.Do(req); err != nil {
		t.Fatal(err)
	}
	var childRendered strings.Builder
	rc := &live.RenderContext{Socket: sock, Uploads: sock.Uploads()}
	if err := childComp.render(&childRendered, rc); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(childRendered.String(), `data-up="1"`) {
		t.Errorf("child upload render = %q, want data-up=\"1\"", childRendered.String())
	}

	// Unmounting child cancels child AND grandchild goroutines in reverse order.
	sendAndWait(t, conn, 200, "root--drop-child", nil)
	select {
	case <-childGoCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("child Go goroutine not canceled on unmount")
	}
	select {
	case <-grandchildGoCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("grandchild Go goroutine not canceled on unmount")
	}
	orderMu.Lock()
	if strings.Join(lifecycle, ",") != "unmount:gc-1,unmount:child-1" {
		t.Errorf("child unmount order = %v, want [unmount:gc-1 unmount:child-1]", lifecycle)
	}
	orderMu.Unlock()

	_ = conn.Close(websocket.StatusNormalClosure, "done")
	waitFor(t, "no goroutine leak", func() bool {
		return runtime.NumGoroutine()-baseline < 6
	})
}

func TestChildTemplateErrorPropagationAndNode(t *testing.T) {
	badChild, err := New[string]("bad", WithRender(func(io.Writer, RenderContext[string]) error {
		return errors.New("child boom")
	}))
	if err != nil {
		t.Fatal(err)
	}
	parentTmpl := template.Must(template.New("p").Parse(`<div>{{.Render .State}}</div>`))
	parent, err := New[AnyComponent]("p", WithState[AnyComponent](badChild), WithTemplate[AnyComponent](parentTmpl))
	if err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	if err := parent.render(&buf, nil); err == nil || !strings.Contains(err.Error(), "child boom") {
		t.Errorf("expected propagated child error, got %v", err)
	}

	// rc.Node handles nil cleanly and streams non-nil child.
	rc := RenderContext[string]{ID: "r"}
	buf.Reset()
	if err := rc.Node(nil).Render(&buf); err != nil {
		t.Errorf("rc.Node(nil) error: %v", err)
	}
	okChild, _ := New[string]("ok", WithState("streamed"), WithHTML[string](`<span>{{.State}}</span>`))
	if err := rc.Node(okChild).Render(&buf); err != nil || buf.String() != "<span>streamed</span>" {
		t.Errorf("rc.Node = (%q, %v), want (<span>streamed</span>, nil)", buf.String(), err)
	}
}
