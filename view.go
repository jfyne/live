package live

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"reflect"
)

type keepStateType struct{}

var keepState = keepStateType{}

// RenderData carries typed state and render metadata to a View renderer.
type RenderData[S any] struct {
	Socket  *Socket
	Uploads UploadContext
	State   S
}

// SocketOf wraps a *Socket with typed accessors for state type S.
// Typed state requires an in-memory SocketStateStore (or a store that returns
// values of concrete type S).
type SocketOf[S any] struct {
	*Socket
}

// State returns the current socket state as S, or the zero value of S if unset
// or of a different type.
func (s *SocketOf[S]) State() S {
	var zero S
	if s == nil || s.Socket == nil {
		return zero
	}
	cur := s.Assigns()
	if cur == nil {
		return zero
	}
	v, ok := cur.(S)
	if !ok {
		slog.Warn("socket state type mismatch", "socket", s.ID(), "got", fmt.Sprintf("%T", cur), "want", fmt.Sprintf("%T", zero))
		return zero
	}
	return v
}

// HasState reports whether the socket currently stores state of type S.
func (s *SocketOf[S]) HasState() bool {
	if s == nil || s.Socket == nil {
		return false
	}
	_, ok := s.Assigns().(S)
	return ok
}

// Set stores state on the socket.
func (s *SocketOf[S]) Set(state S) {
	if s == nil || s.Socket == nil {
		return
	}
	s.Assign(state)
}

// Update atomically applies fn to a copy of the socket's current state (or the
// zero value of S if unset) and stores the result.
func (s *SocketOf[S]) Update(fn func(state *S)) {
	if s == nil || s.Socket == nil || fn == nil {
		return
	}
	s.Socket.Update(func(cur any) any {
		var zero S
		v, ok := cur.(S)
		if !ok {
			if cur != nil {
				slog.Warn("socket state type mismatch", "socket", s.ID(), "got", fmt.Sprintf("%T", cur), "want", fmt.Sprintf("%T", zero))
			}
			v = zero
		}
		fn(&v)
		return v
	})
}

// ViewOption configures a View.
type ViewOption[S any] func(*View[S]) error

// View wraps a standard *Handler with typed state S and non-reverting event
// handlers backed by SocketOf[S].
type View[S any] struct {
	handler *Handler
	mountFn func(ctx context.Context, s *SocketOf[S]) error
}

// NewView creates a typed View wrapping a new *Handler.
func NewView[S any](opts ...ViewOption[S]) (*View[S], error) {
	v := &View[S]{
		handler: NewHandler(),
	}
	v.handler.MountHandler = func(ctx context.Context, s *Socket) (any, error) {
		so := &SocketOf[S]{Socket: s}
		if v.mountFn != nil {
			if err := v.mountFn(ctx, so); err != nil {
				return nil, err
			}
		}
		if !so.HasState() {
			var zero S
			return zero, nil
		}
		return keepState, nil
	}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("view option cannot be nil")
		}
		if err := opt(v); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// Handler returns the underlying *Handler for use with NewHttpHandler and PubSub.
func (v *View[S]) Handler() *Handler {
	return v.handler
}

// WithViewTemplate configures a View to execute a pre-parsed html/template
// with RenderData[S].
func WithViewTemplate[S any](t *template.Template) ViewOption[S] {
	return func(v *View[S]) error {
		if t == nil {
			return errors.New("view template cannot be nil")
		}
		v.handler.RenderHandler = func(_ context.Context, rc *RenderContext) (io.Reader, error) {
			state, _ := rc.Assigns.(S)
			var buf bytes.Buffer
			if err := t.Execute(&buf, RenderData[S]{
				Socket:  rc.Socket,
				Uploads: rc.Uploads,
				State:   state,
			}); err != nil {
				return nil, err
			}
			return &buf, nil
		}
		return nil
	}
}

// WithViewRender configures a custom typed render function on a View.
func WithViewRender[S any](fn func(ctx context.Context, w io.Writer, data RenderData[S]) error) ViewOption[S] {
	return func(v *View[S]) error {
		if fn == nil {
			return errors.New("view render function cannot be nil")
		}
		v.handler.RenderHandler = func(ctx context.Context, rc *RenderContext) (io.Reader, error) {
			state, _ := rc.Assigns.(S)
			var buf bytes.Buffer
			if err := fn(ctx, &buf, RenderData[S]{
				Socket:  rc.Socket,
				Uploads: rc.Uploads,
				State:   state,
			}); err != nil {
				return nil, err
			}
			return &buf, nil
		}
		return nil
	}
}

// WithViewMount configures the mount callback on a View.
func WithViewMount[S any](fn func(ctx context.Context, s *SocketOf[S]) error) ViewOption[S] {
	return func(v *View[S]) error {
		if fn == nil {
			return errors.New("view mount function cannot be nil")
		}
		v.mountFn = fn
		return nil
	}
}

// WithViewUnmount registers an unmount hook on a View.
func WithViewUnmount[S any](fn func(s *SocketOf[S]) error) ViewOption[S] {
	return func(v *View[S]) error {
		if fn == nil {
			return errors.New("view unmount function cannot be nil")
		}
		v.HandleUnmount(fn)
		return nil
	}
}

// WithViewError configures the error handler on a View.
func WithViewError[S any](fn ErrorHandler) ViewOption[S] {
	return func(v *View[S]) error {
		if fn == nil {
			return errors.New("view error handler cannot be nil")
		}
		v.handler.ErrorHandler = fn
		return nil
	}
}

// HandleMount sets the mount callback invoked on initial GET and on WebSocket connect.
func (v *View[S]) HandleMount(fn func(ctx context.Context, s *SocketOf[S]) error) {
	v.mountFn = fn
}

// HandleUnmount registers an additive unmount hook invoked when a socket disconnects.
func (v *View[S]) HandleUnmount(fn func(s *SocketOf[S]) error) {
	if fn == nil {
		return
	}
	v.handler.HandleUnmount(func(s *Socket) error {
		return fn(&SocketOf[S]{Socket: s})
	})
}

// HandleEvent registers a typed client event handler. Because state changes go
// through s.Set or s.Update, returning nil never reverts mid-handler updates.
func (v *View[S]) HandleEvent(event string, fn func(ctx context.Context, s *SocketOf[S], p Params) error) {
	if fn == nil {
		return
	}
	v.handler.HandleEvent(event, func(ctx context.Context, s *Socket, p Params) (any, error) {
		err := fn(ctx, &SocketOf[S]{Socket: s}, p)
		return keepState, err
	})
}

// HandleSelf registers a typed self/broadcast event handler. Broadcast payloads
// are shared concurrently across sockets and must be treated as read-only.
func (v *View[S]) HandleSelf(event string, fn func(ctx context.Context, s *SocketOf[S], data any) error) {
	if fn == nil {
		return
	}
	v.handler.HandleSelf(event, func(ctx context.Context, s *Socket, d any) (any, error) {
		err := fn(ctx, &SocketOf[S]{Socket: s}, d)
		return keepState, err
	})
}

// HandleParams registers a typed URL parameter change handler.
func (v *View[S]) HandleParams(fn func(ctx context.Context, s *SocketOf[S], p Params) error) {
	if fn == nil {
		return
	}
	v.handler.HandleParams(func(ctx context.Context, s *Socket, p Params) (any, error) {
		err := fn(ctx, &SocketOf[S]{Socket: s}, p)
		return keepState, err
	})
}

// HandleSelfPayload registers a self/broadcast handler that decodes the event
// payload to P via DecodePayloadContext. Broadcast payloads are shared
// concurrently across sockets and must be treated as read-only.
func HandleSelfPayload[S any, P any](v *View[S], event string, fn func(ctx context.Context, s *SocketOf[S], payload P) error) {
	if v == nil || fn == nil {
		return
	}
	v.HandleSelf(event, func(ctx context.Context, s *SocketOf[S], data any) error {
		payload, err := DecodePayloadContext[P](ctx, data)
		if err != nil {
			return err
		}
		return fn(ctx, s, payload)
	})
}

func rawSelfDataMatches(data any, raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var orig any
	if err := json.Unmarshal(raw, &orig); err != nil {
		return false
	}
	return reflect.DeepEqual(data, orig)
}

// DecodePayloadContext converts data to P, preferring raw JSON SelfData bytes
// carried in ctx (from Event.UnmarshalJSON) only when data still matches the
// standard JSON decoding of those raw bytes, so large integers preserve exact
// precision across JSON PubSub transports without misdecoding nested items or
// rewritten payloads.
func DecodePayloadContext[P any](ctx context.Context, data any) (P, error) {
	if p, ok := data.(P); ok {
		return p, nil
	}
	if raw, ok := rawSelfDataFromContext(ctx); ok && rawSelfDataMatches(data, raw) {
		if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return DecodePayload[P](nil)
		}
		return DecodePayload[P](raw)
	}
	return DecodePayload[P](data)
}

func isNilAssignable[P any]() bool {
	t := reflect.TypeFor[P]()
	if t == nil {
		return true
	}
	switch t.Kind() {
	case reflect.Interface, reflect.Pointer, reflect.Slice, reflect.Map, reflect.Func, reflect.Chan:
		return true
	default:
		return false
	}
}

// DecodePayload converts data to P using a direct type assertion fast path,
// falling back to JSON round-tripping for json.RawMessage and JSON-decoded
// values (map[string]any, []any, json.Number, string, float64, bool) produced
// by JSON-based PubSub transports. Nil payloads decode to the zero value for
// interface, pointer, slice, map, func, and chan types.
func DecodePayload[P any](data any) (P, error) {
	if p, ok := data.(P); ok {
		return p, nil
	}
	var zero P
	if data == nil {
		if isNilAssignable[P]() {
			return zero, nil
		}
		return zero, fmt.Errorf("expected payload of type %T, got <nil>", zero)
	}
	raw, ok := data.(json.RawMessage)
	if !ok {
		switch data.(type) {
		case map[string]any, []any, json.Number, string, float64, bool:
			var err error
			raw, err = json.Marshal(data)
			if err != nil {
				return zero, fmt.Errorf("encode payload as %T: %w", zero, err)
			}
		default:
			return zero, fmt.Errorf("expected payload of type %T, got %T", zero, data)
		}
	}
	var out P
	if err := json.Unmarshal(raw, &out); err != nil {
		return zero, fmt.Errorf("decode payload as %T: %w", zero, err)
	}
	return out, nil
}
