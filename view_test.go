package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
				s.Go(func(ctx context.Context) {
					if !s.Connected() {
						getGoRan.Store(true)
						return
					}
					wsGoStarted.Store(true)
					// State must already be committed when Go starts even though
					// s.Go was called before s.Set.
					if s.State().Ticks < 1 {
						t.Errorf("expected initial state committed before Go started, got %d", s.State().Ticks)
					}
					_ = s.Self(ctx, "tick", 42)
					<-ctx.Done()
					wsGoCanceled.Store(true)
				})
				if !s.HasState() {
					s.Set(clock{Ticks: 1})
				}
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

func TestViewReviewRegressions(t *testing.T) {
	t.Run("no-op View handlers do not overwrite concurrent Update", func(t *testing.T) {
		v, err := NewView[int](
			WithViewRender(func(_ context.Context, w io.Writer, d RenderData[int]) error {
				_, err := fmt.Fprintf(w, "<html><body>%d</body></html>", d.State)
				return err
			}),
		)
		if err != nil {
			t.Fatal(err)
		}
		v.HandleEvent("noop", func(context.Context, *SocketOf[int], Params) error { return nil })
		v.HandleSelf("noop", func(context.Context, *SocketOf[int], any) error { return nil })
		v.HandleParams(func(context.Context, *SocketOf[int], Params) error { return nil })

		ctx := t.Context()
		e := NewHttpHandler(ctx, v.Handler())
		s := NewSocket(ctx, e, "view-update")
		e.AddSocket(s)
		so := &SocketOf[int]{Socket: s}

		const n = 2000
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range n {
				so.Update(func(c *int) { *c++ })
			}
		}()
		go func() {
			defer wg.Done()
			for range n {
				_ = e.CallEvent(ctx, "noop", s, Event{})
				_ = e.handleSelf(ctx, "noop", s, Event{T: "noop"})
				_ = e.CallParams(ctx, s, Event{T: EventParams})
			}
		}()
		wg.Wait()
		if got := so.State(); got != n {
			t.Fatalf("state = %d, want %d", got, n)
		}
	})

	t.Run("Event JSON round-trip preserves int64 precision and scalar types", func(t *testing.T) {
		roundTrip := func(t *testing.T, v any) any {
			t.Helper()
			b, err := json.Marshal(Event{T: "ev", SelfData: v})
			if err != nil {
				t.Fatalf("marshal %T: %v", v, err)
			}
			var out Event
			if err := json.Unmarshal(b, &out); err != nil {
				t.Fatalf("unmarshal %T: %v", v, err)
			}
			return out.SelfData
		}

		type bigID struct {
			ID int64 `json:"id"`
		}
		gotBig, err := DecodePayload[bigID](roundTrip(t, bigID{ID: 9007199254740993}))
		if err != nil || gotBig.ID != 9007199254740993 {
			t.Fatalf("bigID = (%+v, %v), want 9007199254740993", gotBig, err)
		}

		gotInt, err := DecodePayload[int](roundTrip(t, 42))
		if err != nil || gotInt != 42 {
			t.Fatalf("int = (%d, %v), want 42", gotInt, err)
		}

		gotInt64, err := DecodePayload[int64](roundTrip(t, int64(9007199254740993)))
		if err != nil || gotInt64 != 9007199254740993 {
			t.Fatalf("int64 = (%d, %v), want 9007199254740993", gotInt64, err)
		}

		now := time.Date(2026, 12, 27, 8, 0, 0, 123456000, time.UTC)
		gotTime, err := DecodePayload[time.Time](roundTrip(t, now))
		if err != nil || !gotTime.Equal(now) {
			t.Fatalf("time.Time = (%v, %v), want %v", gotTime, err, now)
		}

		gotBytes, err := DecodePayload[[]byte](roundTrip(t, []byte("hello")))
		if err != nil || string(gotBytes) != "hello" {
			t.Fatalf("[]byte = (%q, %v), want hello", gotBytes, err)
		}

		type roomID string
		gotRoom, err := DecodePayload[roomID](roundTrip(t, roomID("lobby")))
		if err != nil || gotRoom != "lobby" {
			t.Fatalf("roomID = (%q, %v), want lobby", gotRoom, err)
		}

		gotBool, err := DecodePayload[bool](roundTrip(t, true))
		if err != nil || !gotBool {
			t.Fatalf("bool = (%v, %v), want true", gotBool, err)
		}
	})
}
