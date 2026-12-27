package live

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestViewOptionsValidation(t *testing.T) {
	if _, err := NewView[int](nil); err == nil {
		t.Error("expected error for nil option")
	}
	if _, err := NewView[int](WithViewTemplate[int](nil)); err == nil {
		t.Error("expected error for nil template")
	}
	if _, err := NewView[int](WithViewRender[int](nil)); err == nil {
		t.Error("expected error for nil render func")
	}
	if _, err := NewView[int](WithViewMount[int](nil)); err == nil {
		t.Error("expected error for nil mount func")
	}
	if _, err := NewView[int](WithViewUnmount[int](nil)); err == nil {
		t.Error("expected error for nil unmount func")
	}
	if _, err := NewView[int](WithViewError[int](nil)); err == nil {
		t.Error("expected error for nil error handler")
	}
}

func TestViewCounterClockAndChatPatterns(t *testing.T) {
	t.Run("counter with Update and template", func(t *testing.T) {
		type counter struct{ Value int }
		tmpl := template.Must(template.New("c").Parse(`<html><body><span>{{.State.Value}}</span></body></html>`))
		v, err := NewView[counter](WithViewTemplate[counter](tmpl))
		if err != nil {
			t.Fatal(err)
		}
		v.HandleEvent("inc", func(_ context.Context, s *SocketOf[counter], _ Params) error {
			s.Update(func(c *counter) { c.Value++ })
			return nil
		})
		v.HandleParams(func(_ context.Context, s *SocketOf[counter], p Params) error {
			if start := p.Int("start"); start > 0 {
				s.Set(counter{Value: start})
			}
			return nil
		})

		ctx := t.Context()
		e := NewHttpHandler(ctx, v.Handler())
		srv := httptest.NewServer(e)
		defer srv.Close()

		// SSR GET sees HandleParams immediately.
		resp, err := http.Get(srv.URL + "/?start=5")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if !strings.Contains(string(body), ">5</span>") {
			t.Fatalf("SSR body = %s, want >5</span>", body)
		}

		// WS event updates state atomically.
		s := NewSocket(ctx, e, "v-counter")
		e.AddSocket(s)
		s.Assign(counter{Value: 10})
		if err := e.CallEvent(ctx, "inc", s, Event{}); err != nil {
			t.Fatal(err)
		}
		so := &SocketOf[counter]{Socket: s}
		if got := so.State().Value; got != 11 {
			t.Errorf("counter = %d, want 11", got)
		}
	})

	t.Run("clock Go skips GET, defers until mount commits, cancels on unmount", func(t *testing.T) {
		type clock struct{ Ticks int }
		var getGoRan atomic.Bool
		var wsGoStarted atomic.Bool
		var wsGoCanceled atomic.Bool
		var unmounted atomic.Bool

		v, err := NewView[clock](
			WithViewRender(func(_ context.Context, w io.Writer, d RenderData[clock]) error {
				_, err := fmt.Fprintf(w, "<html><body>%d</body></html>", d.State.Ticks)
				return err
			}),
			WithViewMount(func(_ context.Context, s *SocketOf[clock]) error {
				if !s.HasState() {
					s.Set(clock{Ticks: 1})
				}
				s.Go(func(ctx context.Context) {
					if !s.Connected() {
						getGoRan.Store(true)
						return
					}
					wsGoStarted.Store(true)
					// State must already be committed when Go starts.
					if s.State().Ticks < 1 {
						t.Errorf("expected initial state committed before Go started, got %d", s.State().Ticks)
					}
					_ = s.Self(ctx, "tick", 42)
					<-ctx.Done()
					wsGoCanceled.Store(true)
				})
				return nil
			}),
			WithViewUnmount(func(*SocketOf[clock]) error {
				unmounted.Store(true)
				return nil
			}),
		)
		if err != nil {
			t.Fatal(err)
		}
		HandleSelfPayload(v, "tick", func(_ context.Context, s *SocketOf[clock], delta int) error {
			s.Update(func(c *clock) { c.Ticks += delta })
			return nil
		})

		_, url := newIDTestServer(t, v.Handler())
		loadPage(t, url)
		if getGoRan.Load() {
			t.Fatal("s.Go ran during HTTP GET")
		}

		conn, _ := connectPage(t, url, "", "")
		waitFor(t, "ws Go started", wsGoStarted.Load)
		_ = conn.CloseNow()
		waitFor(t, "ws Go canceled and unmounted", func() bool {
			return wsGoCanceled.Load() && unmounted.Load()
		})
	})

	t.Run("chat broadcast with HandleSelfPayload struct and JSON map", func(t *testing.T) {
		type msg struct {
			ID   string
			Text string
		}
		type chatState struct{ Last msg }

		v, err := NewView[chatState](
			WithViewRender(func(_ context.Context, w io.Writer, d RenderData[chatState]) error {
				_, err := fmt.Fprintf(w, "<html><body>%s</body></html>", d.State.Last.Text)
				return err
			}),
		)
		if err != nil {
			t.Fatal(err)
		}
		HandleSelfPayload(v, "new", func(_ context.Context, s *SocketOf[chatState], m msg) error {
			s.Set(chatState{Last: m})
			return nil
		})

		ctx := t.Context()
		e := NewHttpHandler(ctx, v.Handler())
		s := NewSocket(ctx, e, "chat-s")
		e.AddSocket(s)

		// Direct struct payload.
		if err := e.handleSelf(ctx, "new", s, Event{T: "new", SelfData: msg{ID: "1", Text: "direct"}}); err != nil {
			t.Fatal(err)
		}
		so := &SocketOf[chatState]{Socket: s}
		if got := so.State().Last.Text; got != "direct" {
			t.Errorf("got %q, want direct", got)
		}

		// JSON round-tripped map[string]any payload (PubSub).
		if err := e.handleSelf(ctx, "new", s, Event{T: "new", SelfData: map[string]any{"ID": "2", "Text": "pubsub"}}); err != nil {
			t.Fatal(err)
		}
		if got := so.State().Last.Text; got != "pubsub" {
			t.Errorf("got %q, want pubsub", got)
		}

		// Incompatible payload returns error.
		if err := e.handleSelf(ctx, "new", s, Event{T: "new", SelfData: "not-a-msg"}); err == nil {
			t.Error("expected payload decode error")
		}
	})

	t.Run("nil SocketOf methods and mount/error handler", func(t *testing.T) {
		var nilSock *SocketOf[int]
		if nilSock.State() != 0 || nilSock.HasState() {
			t.Error("nil SocketOf should return zero/false")
		}
		nilSock.Set(1)
		nilSock.Update(func(x *int) { *x++ })

		v, err := NewView[int](
			WithViewError[int](func(ctx context.Context, err error) {
				if w := Writer(ctx); w != nil {
					http.Error(w, "custom:"+err.Error(), http.StatusTeapot)
				}
			}),
			WithViewMount(func(context.Context, *SocketOf[int]) error {
				return errors.New("boom")
			}),
		)
		if err != nil {
			t.Fatal(err)
		}
		ctx := t.Context()
		e := NewHttpHandler(ctx, v.Handler())
		rr := httptest.NewRecorder()
		e.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
		if rr.Code != http.StatusTeapot {
			t.Errorf("status = %d, want %d", rr.Code, http.StatusTeapot)
		}
	})
}
