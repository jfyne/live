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
		roundTrip := func(t *testing.T, v any) (context.Context, any) {
			t.Helper()
			b, err := json.Marshal(Event{T: "ev", SelfData: v})
			if err != nil {
				t.Fatalf("marshal %T: %v", v, err)
			}
			var out Event
			if err := json.Unmarshal(b, &out); err != nil {
				t.Fatalf("unmarshal %T: %v", v, err)
			}
			return contextWithRawSelfData(t.Context(), out.rawSelfData), out.SelfData
		}

		type bigID struct {
			ID int64 `json:"id"`
		}
		cBig, vBig := roundTrip(t, bigID{ID: 9007199254740993})
		gotBig, err := DecodePayloadContext[bigID](cBig, vBig)
		if err != nil || gotBig.ID != 9007199254740993 {
			t.Fatalf("bigID = (%+v, %v), want 9007199254740993", gotBig, err)
		}

		cInt, vInt := roundTrip(t, 42)
		gotInt, err := DecodePayloadContext[int](cInt, vInt)
		if err != nil || gotInt != 42 {
			t.Fatalf("int = (%d, %v), want 42", gotInt, err)
		}

		cI64, vI64 := roundTrip(t, int64(9007199254740993))
		gotInt64, err := DecodePayloadContext[int64](cI64, vI64)
		if err != nil || gotInt64 != 9007199254740993 {
			t.Fatalf("int64 = (%d, %v), want 9007199254740993", gotInt64, err)
		}

		now := time.Date(2026, 12, 27, 8, 0, 0, 123456000, time.UTC)
		cTime, vTime := roundTrip(t, now)
		gotTime, err := DecodePayloadContext[time.Time](cTime, vTime)
		if err != nil || !gotTime.Equal(now) {
			t.Fatalf("time.Time = (%v, %v), want %v", gotTime, err, now)
		}

		cBytes, vBytes := roundTrip(t, []byte("hello"))
		gotBytes, err := DecodePayloadContext[[]byte](cBytes, vBytes)
		if err != nil || string(gotBytes) != "hello" {
			t.Fatalf("[]byte = (%q, %v), want hello", gotBytes, err)
		}

		type roomID string
		cRoom, vRoom := roundTrip(t, roomID("lobby"))
		gotRoom, err := DecodePayloadContext[roomID](cRoom, vRoom)
		if err != nil || gotRoom != "lobby" {
			t.Fatalf("roomID = (%q, %v), want lobby", gotRoom, err)
		}

		cBool, vBool := roundTrip(t, true)
		gotBool, err := DecodePayloadContext[bool](cBool, vBool)
		if err != nil || !gotBool {
			t.Fatalf("bool = (%v, %v), want true", gotBool, err)
		}
	})

	t.Run("classic HandleSelf keeps float64 while HandleSelfPayload preserves int64 and allows nil", func(t *testing.T) {
		// Classic handler behind real Event JSON round-trip still gets float64.
		classicH := staticHandler()
		var gotClassic any
		classicH.HandleSelf("num", func(_ context.Context, _ *Socket, d any) (any, error) {
			gotClassic = d
			return nil, nil
		})
		ctx := t.Context()
		classicE := NewHttpHandler(ctx, classicH)
		cs := NewSocket(ctx, classicE, "classic-num")
		classicE.AddSocket(cs)

		b, err := json.Marshal(Event{T: "num", SelfData: 42})
		if err != nil {
			t.Fatal(err)
		}
		var ev Event
		if err := json.Unmarshal(b, &ev); err != nil {
			t.Fatal(err)
		}
		if err := classicE.handleSelf(ctx, "num", cs, ev); err != nil {
			t.Fatal(err)
		}
		if _, ok := gotClassic.(float64); !ok {
			t.Fatalf("classic SelfData = %#v (%T), want float64", gotClassic, gotClassic)
		}

		// Typed HandleSelfPayload behind real Event JSON round-trip preserves int64 precision.
		type bigID struct {
			ID int64 `json:"id"`
		}
		v, err := NewView[int]()
		if err != nil {
			t.Fatal(err)
		}
		var gotBig bigID
		var gotDirect int64
		var gotAny any = "unset"
		initPtr := 1
		gotPtr := &initPtr
		var gotSlice = []int{1}
		var gotMap = map[string]int{"a": 1}
		HandleSelfPayload(v, "big", func(_ context.Context, _ *SocketOf[int], p bigID) error {
			gotBig = p
			return nil
		})
		HandleSelfPayload(v, "i64", func(_ context.Context, _ *SocketOf[int], p int64) error {
			gotDirect = p
			return nil
		})
		HandleSelfPayload(v, "any", func(_ context.Context, _ *SocketOf[int], p any) error {
			gotAny = p
			return nil
		})
		HandleSelfPayload(v, "ptr", func(_ context.Context, _ *SocketOf[int], p *int) error {
			gotPtr = p
			return nil
		})
		HandleSelfPayload(v, "slice", func(_ context.Context, _ *SocketOf[int], p []int) error {
			gotSlice = p
			return nil
		})
		HandleSelfPayload(v, "map", func(_ context.Context, _ *SocketOf[int], p map[string]int) error {
			gotMap = p
			return nil
		})
		HandleSelfPayload(v, "int", func(_ context.Context, _ *SocketOf[int], _ int) error {
			return nil
		})

		ve := NewHttpHandler(ctx, v.Handler())
		vs := NewSocket(ctx, ve, "typed-json")
		ve.AddSocket(vs)

		dispatchJSON := func(event string, val any) error {
			raw, err := json.Marshal(Event{T: event, SelfData: val})
			if err != nil {
				return err
			}
			var decoded Event
			if err := json.Unmarshal(raw, &decoded); err != nil {
				return err
			}
			return ve.handleSelf(ctx, event, vs, decoded)
		}

		if err := dispatchJSON("big", bigID{ID: 9007199254740993}); err != nil || gotBig.ID != 9007199254740993 {
			t.Fatalf("typed bigID = (%+v, %v), want 9007199254740993", gotBig, err)
		}
		if err := dispatchJSON("i64", int64(9007199254740993)); err != nil || gotDirect != 9007199254740993 {
			t.Fatalf("typed int64 = (%d, %v), want 9007199254740993", gotDirect, err)
		}
		if err := ve.handleSelf(ctx, "any", vs, Event{T: "any", SelfData: nil}); err != nil || gotAny != nil {
			t.Fatalf("typed nil any = (%v, %v), want (nil, nil)", gotAny, err)
		}
		if err := ve.handleSelf(ctx, "ptr", vs, Event{T: "ptr", SelfData: nil}); err != nil || gotPtr != nil {
			t.Fatalf("typed nil ptr = (%v, %v), want (nil, nil)", gotPtr, err)
		}
		if err := ve.handleSelf(ctx, "slice", vs, Event{T: "slice", SelfData: nil}); err != nil || gotSlice != nil {
			t.Fatalf("typed nil slice = (%v, %v), want (nil, nil)", gotSlice, err)
		}
		if err := ve.handleSelf(ctx, "map", vs, Event{T: "map", SelfData: nil}); err != nil || gotMap != nil {
			t.Fatalf("typed nil map = (%v, %v), want (nil, nil)", gotMap, err)
		}
		if err := ve.handleSelf(ctx, "int", vs, Event{T: "int", SelfData: nil}); err == nil {
			t.Fatal("expected error decoding nil into int")
		}
	})

	t.Run("wrapping View Handler MountHandler and assigning result preserves state", func(t *testing.T) {
		v, err := NewView[int](
			WithViewMount(func(_ context.Context, s *SocketOf[int]) error {
				s.Set(99)
				return nil
			}),
		)
		if err != nil {
			t.Fatal(err)
		}
		h := v.Handler()
		inner := h.MountHandler
		h.MountHandler = func(ctx context.Context, s *Socket) (any, error) {
			data, err := inner(ctx, s)
			if err != nil {
				return nil, err
			}
			s.Assign(data)
			return data, nil
		}
		ctx := t.Context()
		e := NewHttpHandler(ctx, h)
		s := NewSocket(ctx, e, "wrap-mount")
		e.AddSocket(s)
		data, err := h.MountHandler(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		s.Assign(data)
		so := &SocketOf[int]{Socket: s}
		if !so.HasState() || so.State() != 99 {
			t.Fatalf("wrapped MountHandler state = (%v, %v), want (true, 99)", so.HasState(), so.State())
		}
	})

	t.Run("DecodePayloadContext validates rawSelfData against nested, unrelated, replaced, and mutated payloads", func(t *testing.T) {
		type item struct {
			N int64 `json:"n"`
		}
		v, err := NewView[int]()
		if err != nil {
			t.Fatal(err)
		}
		var gotTyped item
		HandleSelfPayload(v, "env", func(_ context.Context, _ *SocketOf[int], p item) error {
			gotTyped = p
			return nil
		})
		res := make(chan [3]int64, 1)
		h := staticHandler()
		h.HandleSelf("env", func(ctx context.Context, _ *Socket, d any) (any, error) {
			whole, err := DecodePayloadContext[item](ctx, d)
			if err != nil {
				return nil, err
			}
			nested, err := DecodePayloadContext[item](ctx, d.(map[string]any)["items"].([]any)[0])
			if err != nil {
				return nil, err
			}
			other, err := DecodePayloadContext[item](ctx, map[string]any{"n": 7.0})
			if err != nil {
				return nil, err
			}
			res <- [3]int64{whole.N, nested.N, other.N}
			return nil, nil
		})

		ctx := t.Context()
		e := NewHttpHandler(ctx, h)
		s := NewSocket(ctx, e, "decode-ctx")
		e.AddSocket(s)

		var ev Event
		if err := json.Unmarshal([]byte(`{"t":"env","s":{"n":9007199254740993,"items":[{"n":1}]}}`), &ev); err != nil {
			t.Fatal(err)
		}
		if err := e.handleSelf(ctx, "env", s, ev); err != nil {
			t.Fatal(err)
		}
		if got := <-res; got != [3]int64{9007199254740993, 1, 7} {
			t.Fatalf("got %v, want [9007199254740993 1 7]", got)
		}

		// Rewritten SelfData must not decode stale rawSelfData.
		ev.SelfData = map[string]any{"n": 42.0, "items": []any{map[string]any{"n": 2.0}}}
		if err := e.handleSelf(ctx, "env", s, ev); err != nil {
			t.Fatal(err)
		}
		if got := <-res; got != [3]int64{42, 2, 7} {
			t.Fatalf("rewritten got %v, want [42 2 7]", got)
		}

		// In-place mutated SelfData map must also deliver updated value to HandleSelfPayload.
		ve := NewHttpHandler(ctx, v.Handler())
		vs := NewSocket(ctx, ve, "decode-mutated")
		ve.AddSocket(vs)
		var ev2 Event
		if err := json.Unmarshal([]byte(`{"t":"env","s":{"n":9007199254740993}}`), &ev2); err != nil {
			t.Fatal(err)
		}
		ev2.SelfData.(map[string]any)["n"] = 123.0
		if err := ve.handleSelf(ctx, "env", vs, ev2); err != nil {
			t.Fatal(err)
		}
		if gotTyped.N != 123 {
			t.Fatalf("mutated HandleSelfPayload got %d, want 123", gotTyped.N)
		}
	})
}
