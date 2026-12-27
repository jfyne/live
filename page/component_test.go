package page

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	if _, err := New[string]("row-"); !errors.Is(err, ErrInvalidComponentID) {
		t.Errorf("trailing hyphen id err = %v, want ErrInvalidComponentID", err)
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

func TestPageReviewRegressions(t *testing.T) {
	t.Run("Unmount checks pointer identity after duplicate ID failure", func(t *testing.T) {
		var orig *Component[string]
		h := live.NewHandler(
			WithRoot(func(_ context.Context, _ *live.Socket) (AnyComponent, error) {
				return New[string]("root",
					WithMount(func(_ context.Context, c *Context[string]) (string, error) {
						var err error
						orig, err = New[string]("item", WithState("healthy"), WithHTML[string](`<b>{{.State}}</b>`))
						if err != nil {
							return "", err
						}
						if err := c.Mount(orig); err != nil {
							return "", err
						}
						dup, _ := New[string]("item", WithState("dup"), WithHTML[string](`<b>{{.State}}</b>`))
						if err := c.Mount(dup); !errors.Is(err, ErrDuplicateComponentID) {
							return "", fmt.Errorf("expected ErrDuplicateComponentID, got %v", err)
						}
						if err := c.Unmount(dup); err != nil {
							return "", err
						}
						if !orig.isMounted() {
							return "", errors.New("Unmount(dup) removed healthy component")
						}
						return "ok", nil
					}),
					WithHTML[string](`<html><body>{{.State}}</body></html>`),
				)
			}),
		)
		e := live.NewHttpHandler(t.Context(), h)
		srv := httptest.NewServer(e)
		defer srv.Close()

		resp, err := http.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
	})

	t.Run("reentrant unmount does not overflow and blocks orphan mount", func(t *testing.T) {
		var orphanErr error
		var unmounted atomic.Int32
		h := live.NewHandler(
			WithRoot(func(_ context.Context, _ *live.Socket) (AnyComponent, error) {
				return New[string]("root",
					WithMount(func(_ context.Context, c *Context[string]) (string, error) {
						child, err := New[string]("child",
							WithState("c"),
							WithUnmount(func(cc *Context[string]) error {
								unmounted.Add(1)
								orphan, _ := New[string]("orphan", WithState("o"), WithHTML[string](`<i>o</i>`))
								orphanErr = cc.Mount(orphan)
								return cc.NotifyParent(context.Background(), "closed", cc.ID())
							}),
							WithHTML[string](`<span>{{.State}}</span>`),
						)
						if err != nil {
							return "", err
						}
						if err := c.Mount(child); err != nil {
							return "", err
						}
						return "ok", nil
					}),
					WithSelfPayload("closed", func(_ context.Context, c *Context[string], id string) error {
						return c.UnmountID(id)
					}),
					WithEvent("drop", func(_ context.Context, c *Context[string], _ live.Params) error {
						return c.UnmountID("child")
					}),
					WithHTML[string](`<html><body>{{.State}}</body></html>`),
				)
			}),
		)
		srv := httptest.NewServer(live.NewHttpHandler(t.Context(), h))
		defer srv.Close()

		conn, _ := dialWS(t, srv.URL, "")
		sendAndWait(t, conn, 1, "root--drop", nil)
		if !errors.Is(orphanErr, ErrComponentNotMounted) {
			t.Fatalf("Mount inside WithUnmount err = %v, want ErrComponentNotMounted", orphanErr)
		}
		if unmounted.Load() != 1 {
			t.Fatalf("child unmounted %d times, want 1", unmounted.Load())
		}

		// Also verify normal disconnect path.
		conn2, _ := dialWS(t, srv.URL, "")
		_ = conn2.Close(websocket.StatusNormalClosure, "bye")
		waitFor(t, "disconnect reentrant unmount", func() bool {
			return unmounted.Load() == 2
		})
	})

	t.Run("Context.Go strips actor marker, enforces ErrNotInActor, and Render is nil-safe", func(t *testing.T) {
		errsCh := make(chan error, 8)
		selfEntered := make(chan struct{})
		releaseSelf := make(chan struct{})
		selfReturned := make(chan struct{})
		var compCtx *Context[string]

		h := live.NewHandler(
			WithRoot(func(_ context.Context, _ *live.Socket) (AnyComponent, error) {
				return New[string]("root",
					WithMount(func(_ context.Context, c *Context[string]) (string, error) {
						compCtx = c
						other, _ := New[string]("other", WithState("x"), WithHTML[string](`<i>x</i>`))
						if err := c.Mount(other); err != nil {
							return "", err
						}
						c.Go(func(gctx context.Context) {
							dummy, _ := New[string]("dummy", WithState("d"), WithHTML[string](`<i>d</i>`))
							errsCh <- c.Mount(dummy)
							errsCh <- c.Unmount(other)
							errsCh <- c.UnmountID("other")
							errsCh <- c.Send(gctx, other, "ev", nil)
							errsCh <- c.SendID(gctx, "other", "ev", nil)
							errsCh <- c.NotifyParent(gctx, "ev", nil)
							if err := c.Socket().Render(gctx); err != nil {
								t.Errorf("Socket.Render from Go failed: %v", err)
							}
							if err := c.Render(gctx); err != nil {
								t.Errorf("Context.Render from Go failed: %v", err)
							}
							_ = c.Self(gctx, "block", nil)
							close(selfReturned)
						})
						return "ready", nil
					}),
					WithSelf("block", func(_ context.Context, _ *Context[string], _ any) error {
						close(selfEntered)
						<-releaseSelf
						return nil
					}),
					WithHTML[string](`<html><body>{{.State}}</body></html>`),
				)
			}),
		)
		srv := httptest.NewServer(live.NewHttpHandler(t.Context(), h))
		defer srv.Close()

		conn, _ := dialWS(t, srv.URL, "")
		for i := range 6 {
			select {
			case err := <-errsCh:
				if !errors.Is(err, ErrNotInActor) {
					t.Fatalf("off-actor tree op %d err = %v, want ErrNotInActor", i, err)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("timed out waiting for off-actor error %d", i)
			}
		}

		// c.Self(gctx, ...) must block until actor handles "block".
		<-selfEntered
		select {
		case <-selfReturned:
			t.Fatal("c.Self inside Context.Go returned immediately without waiting for actor")
		case <-time.After(50 * time.Millisecond):
		}
		close(releaseSelf)
		<-selfReturned

		_ = conn.Close(websocket.StatusNormalClosure, "bye")
		waitFor(t, "unmount clears socket", func() bool {
			return compCtx.Socket() == nil
		})
		if err := compCtx.Render(context.Background()); !errors.Is(err, ErrComponentNotMounted) {
			t.Fatalf("Context.Render after unmount err = %v, want ErrComponentNotMounted", err)
		}
	})

	t.Run("WithUnmount runs on graceful shutdown when engine ctx cancels", func(t *testing.T) {
		rootCtx, rootCancel := context.WithCancel(context.Background())
		defer rootCancel()
		mounted := make(chan struct{})
		var mountOnce sync.Once
		var unmounted atomic.Bool
		h := live.NewHandler(
			WithRoot(func(_ context.Context, _ *live.Socket) (AnyComponent, error) {
				return New[string]("root",
					WithState("ok"),
					WithMount(func(_ context.Context, c *Context[string]) (string, error) {
						if c.Connected() {
							mountOnce.Do(func() { close(mounted) })
						}
						return "ok", nil
					}),
					WithUnmount(func(*Context[string]) error {
						unmounted.Store(true)
						return nil
					}),
					WithHTML[string](`<html><body>{{.State}}</body></html>`),
				)
			}),
		)
		srv := httptest.NewUnstartedServer(live.NewHttpHandler(rootCtx, h))
		srv.Config.BaseContext = func(net.Listener) context.Context { return rootCtx }
		srv.Start()
		defer srv.Close()

		conn, _ := dialWS(t, srv.URL, "")
		defer conn.CloseNow()
		// Drain incoming frames like a browser so StatusGoingAway completes promptly.
		go func() {
			for {
				if _, _, err := conn.Read(context.Background()); err != nil {
					return
				}
			}
		}()
		select {
		case <-mounted:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for websocket page mount")
		}
		rootCancel()
		waitFor(t, "WithUnmount on graceful shutdown", unmounted.Load)
	})

	t.Run("child mounted during WithParams receives those params", func(t *testing.T) {
		h := live.NewHandler(
			WithRoot(func(_ context.Context, _ *live.Socket) (AnyComponent, error) {
				var active AnyComponent
				return New[AnyComponent]("root",
					WithParams(func(_ context.Context, c *Context[AnyComponent], p live.Params) error {
						if p.String("tab") == "details" && active == nil {
							ch, err := New[string]("details",
								WithState("unset"),
								WithParams(func(_ context.Context, cc *Context[string], cp live.Params) error {
									cc.Set("item=" + cp.String("item"))
									return nil
								}),
								WithHTML[string](`<span id="det">{{.State}}</span>`),
							)
							if err != nil {
								return err
							}
							if err := c.Mount(ch); err != nil {
								return err
							}
							active = ch
							c.Set(ch)
						}
						return nil
					}),
					WithHTML[AnyComponent](`<html><body>{{if .State}}{{$.Render .State}}{{end}}</body></html>`),
				)
			}),
		)
		srv := httptest.NewServer(live.NewHttpHandler(t.Context(), h))
		defer srv.Close()

		resp, err := http.Get(srv.URL + "/?tab=details&item=42")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if !strings.Contains(string(body), `>item=42</span>`) {
			t.Fatalf("GET body = %s, want >item=42</span>", body)
		}

		conn, _ := dialWS(t, srv.URL, "")
		if got := sendAndWait(t, conn, 1, live.EventParams, map[string]string{"tab": "details", "item": "99"}); !strings.Contains(got, "item=99") {
			t.Fatalf("live-patch params = %q, want item=99", got)
		}
	})

	t.Run("child Go waits for outermost mount and skips on parent rollback", func(t *testing.T) {
		var parentCommitted atomic.Bool
		childSawCommitted := make(chan bool, 1)

		hOK := live.NewHandler(
			WithRoot(func(_ context.Context, _ *live.Socket) (AnyComponent, error) {
				return New[string]("root",
					WithMount(func(_ context.Context, c *Context[string]) (string, error) {
						ch, err := New[string]("child",
							WithMount(func(_ context.Context, cc *Context[string]) (string, error) {
								cc.Go(func(context.Context) {
									childSawCommitted <- parentCommitted.Load()
								})
								return "c", nil
							}),
							WithHTML[string](`<b>{{.State}}</b>`),
						)
						if err != nil {
							return "", err
						}
						if err := c.Mount(ch); err != nil {
							return "", err
						}
						time.Sleep(30 * time.Millisecond)
						parentCommitted.Store(true)
						return "p", nil
					}),
					WithHTML[string](`<html><body>{{.State}}</body></html>`),
				)
			}),
		)
		srvOK := httptest.NewServer(live.NewHttpHandler(t.Context(), hOK))
		defer srvOK.Close()
		conn, _ := dialWS(t, srvOK.URL, "")
		defer conn.CloseNow()
		select {
		case ok := <-childSawCommitted:
			if !ok {
				t.Fatal("child Go ran before parent mount committed")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("child Go never ran")
		}

		var failedChildGo atomic.Bool
		hFail := live.NewHandler(
			WithRoot(func(_ context.Context, _ *live.Socket) (AnyComponent, error) {
				return New[string]("root",
					WithMount(func(_ context.Context, c *Context[string]) (string, error) {
						ch, _ := New[string]("child",
							WithMount(func(_ context.Context, cc *Context[string]) (string, error) {
								cc.Go(func(context.Context) {
									failedChildGo.Store(true)
								})
								return "c", nil
							}),
							WithHTML[string](`<b>{{.State}}</b>`),
						)
						if err := c.Mount(ch); err != nil {
							return "", err
						}
						if c.Connected() {
							return "", errors.New("parent failed")
						}
						return "get-ok", nil
					}),
					WithHTML[string](`<html><body>{{.State}}</body></html>`),
				)
			}),
		)
		srvFail := httptest.NewServer(live.NewHttpHandler(t.Context(), hFail))
		defer srvFail.Close()
		resp, err := http.Get(srvFail.URL)
		if err != nil {
			t.Fatal(err)
		}
		getBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		m := testSocketIDRe.FindStringSubmatch(string(getBody))
		if m == nil {
			t.Fatalf("missing live-socket-id in %s", getBody)
		}
		wsURL := "ws" + strings.TrimPrefix(srvFail.URL, "http") + "?_psid=" + m[1]
		connFail, _, err := websocket.Dial(t.Context(), wsURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer connFail.CloseNow()
		time.Sleep(50 * time.Millisecond)
		if failedChildGo.Load() {
			t.Fatal("child Go ran despite parent mount failure and rollback")
		}
	})

	t.Run("plain goroutine capturing handler ctx gets ErrNotInActor on Send and NotifyParent", func(t *testing.T) {
		errsCh := make(chan error, 2)
		h := live.NewHandler(
			WithRoot(func(_ context.Context, _ *live.Socket) (AnyComponent, error) {
				var child *Component[string]
				return New[string]("root",
					WithMount(func(_ context.Context, c *Context[string]) (string, error) {
						var err error
						child, err = New[string]("child",
							WithState("c"),
							WithSelf("ev", func(_ context.Context, _ *Context[string], _ any) error {
								t.Error("child self ran off actor")
								return nil
							}),
							WithHTML[string](`<span>{{.State}}</span>`),
						)
						if err != nil {
							return "", err
						}
						return "ok", c.Mount(child)
					}),
					WithEvent("spawn", func(hctx context.Context, c *Context[string], _ live.Params) error {
						done := make(chan struct{})
						go func() {
							defer close(done)
							errsCh <- c.Send(hctx, child, "ev", nil)
							errsCh <- c.NotifyParent(hctx, "ev", nil)
						}()
						<-done
						return nil
					}),
					WithHTML[string](`<html><body>{{.State}}</body></html>`),
				)
			}),
		)
		srv := httptest.NewServer(live.NewHttpHandler(t.Context(), h))
		defer srv.Close()
		conn, _ := dialWS(t, srv.URL, "")
		sendAndWait(t, conn, 1, "root--spawn", nil)
		for i := range 2 {
			if err := <-errsCh; !errors.Is(err, ErrNotInActor) {
				t.Fatalf("captured ctx op %d err = %v, want ErrNotInActor", i, err)
			}
		}
	})

	t.Run("failed WS constructor does not unmount GET page", func(t *testing.T) {
		var unmounts atomic.Int32
		h := live.NewHandler(
			WithRoot(func(_ context.Context, s *live.Socket) (AnyComponent, error) {
				if s != nil && s.Connected() {
					return nil, errors.New("ws ctor fail")
				}
				return New[string]("root",
					WithState("get"),
					WithUnmount(func(*Context[string]) error {
						unmounts.Add(1)
						return nil
					}),
					WithHTML[string](`<html><body>{{.State}}</body></html>`),
				)
			}),
		)
		srv := httptest.NewServer(live.NewHttpHandler(t.Context(), h))
		defer srv.Close()
		resp, err := http.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		m := testSocketIDRe.FindStringSubmatch(string(body))
		if m == nil {
			t.Fatalf("missing live-socket-id in %s", body)
		}
		wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "?_psid=" + m[1]
		conn, _, err := websocket.Dial(t.Context(), wsURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		rctx, rcancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer rcancel()
		for {
			if _, _, err := conn.Read(rctx); err != nil {
				break
			}
		}
		if unmounts.Load() != 0 {
			t.Fatalf("GET page unmounted %d times on failed WS constructor, want 0", unmounts.Load())
		}
	})

	t.Run("component replaced with same ID during WithParams receives params", func(t *testing.T) {
		var replacementGot string
		h := live.NewHandler(
			WithRoot(func(_ context.Context, _ *live.Socket) (AnyComponent, error) {
				replaced := false
				return New[string]("root",
					WithState("ok"),
					WithMount(func(_ context.Context, c *Context[string]) (string, error) {
						ch, err := New[string]("slot",
							WithState("v1"),
							WithParams(func(_ context.Context, cc *Context[string], p live.Params) error {
								if !replaced {
									replaced = true
									if err := c.UnmountID("slot"); err != nil {
										return err
									}
									next, err := New[string]("slot",
										WithState("v2"),
										WithParams(func(_ context.Context, nc *Context[string], np live.Params) error {
											replacementGot = np.String("k")
											nc.Set(replacementGot)
											return nil
										}),
										WithHTML[string](`<span>{{.State}}</span>`),
									)
									if err != nil {
										return err
									}
									return c.Mount(next)
								}
								return nil
							}),
							WithHTML[string](`<span>{{.State}}</span>`),
						)
						if err != nil {
							return "", err
						}
						return "ok", c.Mount(ch)
					}),
					WithHTML[string](`<html><body>{{.State}}</body></html>`),
				)
			}),
		)
		srv := httptest.NewServer(live.NewHttpHandler(t.Context(), h))
		defer srv.Close()
		resp, err := http.Get(srv.URL + "/?k=replaced-val")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if replacementGot != "replaced-val" {
			t.Fatalf("replacement params = %q, want replaced-val", replacementGot)
		}
	})

	t.Run("broadcast with double dash reaches subscriber and unsubscribed topic returns nil", func(t *testing.T) {
		p := newPage(t.Context(), nil)
		chatComp, err := New[string]("chat",
			WithState("ok"),
			WithBroadcastPayload("chat--general", func(_ context.Context, _ *Context[string], _ string) error {
				return nil
			}),
			WithHTML[string](`<html><body>{{.State}}</body></html>`),
		)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.mountComponent("", chatComp); err != nil {
			t.Fatal(err)
		}
		if err := p.dispatchSelf(t.Context(), "no--subscriber", "x"); err != nil {
			t.Fatalf("unsubscribed broadcast returned error: %v", err)
		}

		got := make(chan string, 1)
		h := live.NewHandler(
			WithRoot(func(_ context.Context, _ *live.Socket) (AnyComponent, error) {
				return New[string]("chat",
					WithState("ok"),
					WithBroadcastPayload("chat--general", func(_ context.Context, _ *Context[string], msg string) error {
						got <- msg
						return nil
					}),
					WithHTML[string](`<html><body>{{.State}}</body></html>`),
				)
			}),
		)
		e := live.NewHttpHandler(t.Context(), h)
		srv := httptest.NewServer(e)
		defer srv.Close()
		conn, _ := dialWS(t, srv.URL, "")
		defer conn.CloseNow()
		if err := e.Broadcast("chat--general", "hello"); err != nil {
			t.Fatal(err)
		}
		select {
		case msg := <-got:
			if msg != "hello" {
				t.Fatalf("broadcast msg = %q, want hello", msg)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("chat--general broadcast not delivered")
		}
	})

	t.Run("panicking mount discards deferred Go goroutines", func(t *testing.T) {
		var childGoRan atomic.Bool
		h := live.NewHandler(
			WithRoot(func(_ context.Context, _ *live.Socket) (AnyComponent, error) {
				return New[string]("root",
					WithMount(func(_ context.Context, c *Context[string]) (string, error) {
						ch, _ := New[string]("child",
							WithMount(func(_ context.Context, cc *Context[string]) (string, error) {
								cc.Go(func(context.Context) {
									childGoRan.Store(true)
								})
								return "c", nil
							}),
							WithHTML[string](`<b>{{.State}}</b>`),
						)
						if err := c.Mount(ch); err != nil {
							return "", err
						}
						if c.Connected() {
							panic("mount panic")
						}
						return "get-ok", nil
					}),
					WithHTML[string](`<html><body>{{.State}}</body></html>`),
				)
			}),
		)
		srv := httptest.NewServer(live.NewHttpHandler(t.Context(), h))
		defer srv.Close()
		resp, err := http.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		m := testSocketIDRe.FindStringSubmatch(string(body))
		if m == nil {
			t.Fatalf("missing live-socket-id in %s", body)
		}
		wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "?_psid=" + m[1]
		conn, _, err := websocket.Dial(t.Context(), wsURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		time.Sleep(50 * time.Millisecond)
		if childGoRan.Load() {
			t.Fatal("child Go ran despite panicking parent mount")
		}
	})

	t.Run("Send checks pointer identity for replaced target", func(t *testing.T) {
		var sendErr error
		var replacementCalled atomic.Bool
		h := live.NewHandler(
			WithRoot(func(_ context.Context, _ *live.Socket) (AnyComponent, error) {
				return New[string]("root",
					WithMount(func(_ context.Context, c *Context[string]) (string, error) {
						stale, _ := New[string]("slot", WithState("old"), WithHTML[string](`<b>{{.State}}</b>`))
						if err := c.Mount(stale); err != nil {
							return "", err
						}
						if err := c.Unmount(stale); err != nil {
							return "", err
						}
						next, _ := New[string]("slot",
							WithState("new"),
							WithSelf("ping", func(_ context.Context, _ *Context[string], _ any) error {
								replacementCalled.Store(true)
								return nil
							}),
							WithHTML[string](`<b>{{.State}}</b>`),
						)
						if err := c.Mount(next); err != nil {
							return "", err
						}
						sendErr = c.Send(context.Background(), stale, "ping", nil)
						return "ok", nil
					}),
					WithHTML[string](`<html><body>{{.State}}</body></html>`),
				)
			}),
		)
		srv := httptest.NewServer(live.NewHttpHandler(t.Context(), h))
		defer srv.Close()
		resp, err := http.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if !errors.Is(sendErr, ErrComponentNotMounted) {
			t.Fatalf("Send(stale) err = %v, want ErrComponentNotMounted", sendErr)
		}
		if replacementCalled.Load() {
			t.Fatal("Send(stale) delivered to replacement component")
		}
	})

	t.Run("constructor nil mount and render errors return HTTP 500", func(t *testing.T) {
		cases := []struct {
			name string
			ctor RootConstructor
		}{
			{"constructor error", func(context.Context, *live.Socket) (AnyComponent, error) {
				return nil, errors.New("ctor boom")
			}},
			{"nil component", func(context.Context, *live.Socket) (AnyComponent, error) {
				return nil, nil
			}},
			{"mount error", func(context.Context, *live.Socket) (AnyComponent, error) {
				return New[string]("r",
					WithMount(func(context.Context, *Context[string]) (string, error) {
						return "", errors.New("mount boom")
					}),
					WithHTML[string](`<html><body>ok</body></html>`),
				)
			}},
			{"render error", func(context.Context, *live.Socket) (AnyComponent, error) {
				return New[string]("r",
					WithRender(func(io.Writer, RenderContext[string]) error {
						return errors.New("render boom")
					}),
				)
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				e := live.NewHttpHandler(t.Context(), live.NewHandler(WithRoot(tc.ctor)))
				rr := httptest.NewRecorder()
				e.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
				if rr.Code != http.StatusInternalServerError {
					t.Fatalf("%s status = %d, want 500 (body=%q)", tc.name, rr.Code, rr.Body.String())
				}
			})
		}
	})

	t.Run("missing self handler returns ErrNoSelfHandler and reaches client as error", func(t *testing.T) {
		var notifyErr, sendErr, sendIDErr error
		h := live.NewHandler(
			WithRoot(func(_ context.Context, _ *live.Socket) (AnyComponent, error) {
				return New[string]("root",
					WithState("ok"),
					WithEvent("add", func(_ context.Context, c *Context[string], _ live.Params) error {
						kid, err := New[string]("kid",
							WithState("k"),
							WithEvent("notify", func(ctx context.Context, cc *Context[string], _ live.Params) error {
								notifyErr = cc.NotifyParent(ctx, "nosuch", nil)
								return notifyErr
							}),
							WithEvent("send", func(ctx context.Context, cc *Context[string], _ live.Params) error {
								sendErr = cc.Send(ctx, cc.comp, "nosuch", nil)
								return sendErr
							}),
							WithEvent("sendid", func(ctx context.Context, cc *Context[string], _ live.Params) error {
								sendIDErr = cc.SendID(ctx, "root", "nosuch", nil)
								return sendIDErr
							}),
							WithHTML[string](`<span>{{.State}}</span>`),
						)
						if err != nil {
							return err
						}
						return c.Mount(kid)
					}),
					WithHTML[string](`<html><body>{{.State}}</body></html>`),
				)
			}),
		)
		srv := httptest.NewServer(live.NewHttpHandler(t.Context(), h))
		defer srv.Close()
		conn, _ := dialWS(t, srv.URL, "")
		sendAndWait(t, conn, 1, "root--add", nil)

		collectErr := func(id int, evName string) bool {
			b, _ := json.Marshal(live.Event{T: evName, ID: id, Data: json.RawMessage(`{}`)})
			if err := conn.Write(t.Context(), websocket.MessageText, b); err != nil {
				t.Fatal(err)
			}
			sawErr := false
			for {
				ev := readWS(t, conn)
				if ev.T == live.EventError {
					sawErr = true
				}
				if ev.T == live.EventAck && ev.ID == id {
					return sawErr
				}
			}
		}

		if !collectErr(2, "kid--notify") {
			t.Fatal("NotifyParent missing self handler did not reach client as EventError")
		}
		if !collectErr(3, "kid--send") {
			t.Fatal("Send missing self handler did not reach client as EventError")
		}
		if !collectErr(4, "kid--sendid") {
			t.Fatal("SendID missing self handler did not reach client as EventError")
		}
		for name, err := range map[string]error{"NotifyParent": notifyErr, "Send": sendErr, "SendID": sendIDErr} {
			if !errors.Is(err, ErrNoSelfHandler) {
				t.Fatalf("%s err = %v, want ErrNoSelfHandler", name, err)
			}
			if errors.Is(err, live.ErrNoEventHandler) {
				t.Fatalf("%s err = %v must not wrap live.ErrNoEventHandler", name, err)
			}
		}
	})

	t.Run("mistyped Self on mounted component returns ErrNoSelfHandler while unmounted and unsubscribed stay silent", func(t *testing.T) {
		p := newPage(t.Context(), nil)
		root, err := New[int]("root",
			WithSelf("real", func(context.Context, *Context[int], any) error { return nil }),
			WithHTML[int](`<html><body>{{.State}}</body></html>`),
		)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.mountComponent("", root); err != nil {
			t.Fatal(err)
		}
		if err := p.dispatchSelf(t.Context(), "root--typo", 1); !errors.Is(err, ErrNoSelfHandler) {
			t.Fatalf("root--typo err = %v, want ErrNoSelfHandler", err)
		}
		if err := p.dispatchSelf(t.Context(), "gone--x", 1); err != nil {
			t.Fatalf("gone--x err = %v, want nil", err)
		}
		if err := p.dispatchSelf(t.Context(), "topic", 1); err != nil {
			t.Fatalf("unsubscribed topic err = %v, want nil", err)
		}
	})

	t.Run("panic in unmount hook still runs all hooks and cancels page context", func(t *testing.T) {
		for _, who := range []string{"a", "b", "root"} {
			t.Run(who, func(t *testing.T) {
				p := newPage(t.Context(), nil)
				var ran []string
				hook := func(id string) Option[int] {
					return WithUnmount(func(*Context[int]) error {
						ran = append(ran, id)
						if id == who {
							panic("boom " + id)
						}
						return nil
					})
				}
				a, err := New[int]("a", WithHTML[int](`<b>{{.State}}</b>`), hook("a"))
				if err != nil {
					t.Fatal(err)
				}
				b, err := New[int]("b", WithHTML[int](`<b>{{.State}}</b>`), hook("b"))
				if err != nil {
					t.Fatal(err)
				}
				root, err := New[int]("root",
					WithHTML[int](`<html><body>{{.State}}</body></html>`),
					hook("root"),
					WithMount(func(_ context.Context, c *Context[int]) (int, error) {
						return 0, errors.Join(c.Mount(a), c.Mount(b))
					}),
				)
				if err != nil {
					t.Fatal(err)
				}
				if err := p.mountComponent("", root); err != nil {
					t.Fatal(err)
				}
				unmountErr := p.Unmount()
				slices.Sort(ran)
				if !slices.Equal(ran, []string{"a", "b", "root"}) {
					t.Fatalf("ran = %v, want [a b root]", ran)
				}
				if unmountErr == nil || !strings.Contains(unmountErr.Error(), "boom "+who) {
					t.Fatalf("unmount err = %v, want panic for %s", unmountErr, who)
				}
				if p.ctx.Err() == nil {
					t.Fatal("page context was not cancelled")
				}
				if len(p.components) != 0 || a.isMounted() || b.isMounted() || root.isMounted() {
					t.Fatalf("incomplete teardown: left=%d a=%v b=%v root=%v", len(p.components), a.isMounted(), b.isMounted(), root.isMounted())
				}
			})
		}
	})

	t.Run("failed child mount preserves parent Go while skipping child and grandchild Go, and failed root runs none", func(t *testing.T) {
		var parentGo, childGo, grandGo atomic.Int64
		h := live.NewHandler(
			WithRoot(func(_ context.Context, _ *live.Socket) (AnyComponent, error) {
				return New[int]("root",
					WithHTML[int](`<html><body>{{.State}}</body></html>`),
					WithSelf("hello", func(_ context.Context, c *Context[int], _ any) error {
						c.Go(func(context.Context) { parentGo.Add(1) })
						return nil
					}),
					WithEvent("fail", func(ctx context.Context, c *Context[int], _ live.Params) error {
						grand, _ := New[int]("grand",
							WithHTML[int](`<b>{{.State}}</b>`),
							WithMount(func(_ context.Context, cc *Context[int]) (int, error) {
								cc.Go(func(context.Context) { grandGo.Add(1) })
								return 0, nil
							}),
						)
						child, _ := New[int]("child",
							WithHTML[int](`<b>{{.State}}</b>`),
							WithMount(func(_ context.Context, cc *Context[int]) (int, error) {
								cc.Go(func(context.Context) { childGo.Add(1) })
								if err := errors.Join(cc.Mount(grand), cc.NotifyParent(ctx, "hello", nil)); err != nil {
									return 0, err
								}
								return 0, errors.New("child failed")
							}),
						)
						_ = c.Mount(child)
						return nil
					}),
				)
			}),
		)
		srv := httptest.NewServer(live.NewHttpHandler(t.Context(), h))
		defer srv.Close()
		conn, _ := dialWS(t, srv.URL, "")
		sendAndWait(t, conn, 1, "root--fail", nil)
		time.Sleep(150 * time.Millisecond)
		if parentGo.Load() != 1 || childGo.Load() != 0 || grandGo.Load() != 0 {
			t.Fatalf("parentGo=%d childGo=%d grandGo=%d, want 1, 0, 0", parentGo.Load(), childGo.Load(), grandGo.Load())
		}

		// Failed root mount must run zero Go callbacks.
		var rootFailGo atomic.Int64
		p := newPage(t.Context(), nil)
		kid, _ := New[int]("kid",
			WithHTML[int](`<b>{{.State}}</b>`),
			WithMount(func(_ context.Context, c *Context[int]) (int, error) {
				c.Go(func(context.Context) { rootFailGo.Add(1) })
				return 0, nil
			}),
		)
		root, _ := New[int]("root",
			WithHTML[int](`<html><body>{{.State}}</body></html>`),
			WithMount(func(_ context.Context, c *Context[int]) (int, error) {
				c.Go(func(context.Context) { rootFailGo.Add(1) })
				return 0, errors.Join(c.Mount(kid), errors.New("root failed"))
			}),
		)
		if err := p.mountComponent("", root); err == nil {
			t.Fatal("expected root mount error")
		}
		time.Sleep(100 * time.Millisecond)
		if rootFailGo.Load() != 0 {
			t.Fatalf("rootFailGo = %d, want 0", rootFailGo.Load())
		}
	})
}
