package page

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/jfyne/live"
)

var (
	// ErrInvalidComponentID is returned when a component ID is empty, contains "--", or ends with "-".
	ErrInvalidComponentID = errors.New("invalid component ID")
	// ErrDuplicateComponentID is returned when mounting a component whose ID is already mounted on the page.
	ErrDuplicateComponentID = errors.New("duplicate component ID")
	// ErrComponentNotMounted is returned when an operation requires a mounted component.
	ErrComponentNotMounted = errors.New("component is not mounted")
	// ErrComponentAlreadyMounted is returned when mounting a component that is already mounted.
	ErrComponentAlreadyMounted = errors.New("component is already mounted")
	// ErrNoParent is returned when NotifyParent is called on the root component.
	ErrNoParent = errors.New("component has no parent")
	// ErrNoSelfHandler is returned when a mounted component has no matching WithSelf handler.
	ErrNoSelfHandler = errors.New("component missing self handler")
	// ErrNotInActor is returned when a page tree operation is called off the socket actor goroutine.
	ErrNotInActor = errors.New("component tree operation must run on the socket actor (use Context.Self from Context.Go)")
)

const eventSeparator = "--"

func isValidComponentID(id string) bool {
	return id != "" && !strings.Contains(id, eventSeparator) && !strings.HasSuffix(id, "-")
}

// AnyComponent lets parent components hold and render heterogeneous child components.
type AnyComponent interface {
	ID() string
	mount(ctx context.Context, p *Page, parentID string, cancel context.CancelFunc) error
	unmount() error
	markUnmounted()
	dispatchEvent(ctx context.Context, event string, params live.Params) error
	dispatchSelf(ctx context.Context, event string, data any) error
	dispatchBroadcast(ctx context.Context, topic string, data any) error
	dispatchParams(ctx context.Context, params live.Params) error
	hasBroadcast(topic string) bool
	hasSelf(event string) bool
	hasParams() bool
	render(w io.Writer, rc *live.RenderContext) error
	context() context.Context
	cancelContext()
	isMounted() bool
}

// Option configures a Component[S].
type Option[S any] func(c *Component[S]) error

// Component is a typed, stateful UI widget scoped to a single socket's Page tree.
type Component[S any] struct {
	id string

	stateMu sync.RWMutex
	state   S

	onMount        func(ctx context.Context, c *Context[S]) (S, error)
	onUnmount      func(c *Context[S]) error
	events         map[string]func(ctx context.Context, c *Context[S], p live.Params) error
	selfs          map[string]func(ctx context.Context, c *Context[S], data any) error
	broadcasts     map[string]func(ctx context.Context, c *Context[S], data any) error
	paramsHandlers []func(ctx context.Context, c *Context[S], p live.Params) error
	renderer       func(w io.Writer, rc RenderContext[S]) error

	page     *Page
	parentID string
	ctx      context.Context
	cancel   context.CancelFunc
	mounted  bool
}

// New creates a new typed Component with a validated ID and options.
func New[S any](id string, opts ...Option[S]) (*Component[S], error) {
	if !isValidComponentID(id) {
		return nil, fmt.Errorf("%w: %q (must be non-empty, not contain %q, and not end with %q)", ErrInvalidComponentID, id, eventSeparator, "-")
	}
	c := &Component[S]{
		id:         id,
		events:     map[string]func(ctx context.Context, c *Context[S], p live.Params) error{},
		selfs:      map[string]func(ctx context.Context, c *Context[S], data any) error{},
		broadcasts: map[string]func(ctx context.Context, c *Context[S], data any) error{},
	}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("component option cannot be nil")
		}
		if err := opt(c); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// ID returns the component's unique ID on its page.
func (c *Component[S]) ID() string {
	if c == nil {
		return ""
	}
	return c.id
}

// Event scopes an event name to this component instance.
func (c *Component[S]) Event(name string) string {
	if c == nil {
		return name
	}
	return c.id + eventSeparator + name
}

// State returns a snapshot of the component's current state.
func (c *Component[S]) State() S {
	var zero S
	if c == nil {
		return zero
	}
	c.stateMu.RLock()
	s := c.state
	c.stateMu.RUnlock()
	return s
}

func (c *Component[S]) newContext() *Context[S] {
	return &Context[S]{comp: c}
}

func (c *Component[S]) mount(ctx context.Context, p *Page, parentID string, cancel context.CancelFunc) error {
	if c == nil {
		return errors.New("component cannot be nil")
	}
	c.stateMu.Lock()
	c.page = p
	c.parentID = parentID
	c.ctx = ctx
	c.cancel = cancel
	c.mounted = true
	c.stateMu.Unlock()

	if c.onMount != nil {
		state, err := c.onMount(ctx, c.newContext())
		if err != nil {
			return err
		}
		c.stateMu.Lock()
		c.state = state
		c.stateMu.Unlock()
	}
	return nil
}

func (c *Component[S]) unmount() error {
	if c == nil || c.onUnmount == nil {
		return nil
	}
	return c.onUnmount(c.newContext())
}

func (c *Component[S]) markUnmounted() {
	if c == nil {
		return
	}
	c.stateMu.Lock()
	c.mounted = false
	c.page = nil
	c.parentID = ""
	c.ctx = nil
	c.cancel = nil
	c.stateMu.Unlock()
}

func (c *Component[S]) dispatchEvent(ctx context.Context, event string, params live.Params) error {
	if c == nil {
		return live.ErrNoEventHandler
	}
	fn, ok := c.events[event]
	if !ok {
		return fmt.Errorf("component %q missing event handler for %q: %w", c.id, event, live.ErrNoEventHandler)
	}
	return fn(ctx, c.newContext(), params)
}

func (c *Component[S]) dispatchSelf(ctx context.Context, event string, data any) error {
	if c == nil {
		return ErrNoSelfHandler
	}
	fn, ok := c.selfs[event]
	if !ok {
		return fmt.Errorf("component %q missing self handler for %q: %w", c.id, event, ErrNoSelfHandler)
	}
	return fn(ctx, c.newContext(), data)
}

func (c *Component[S]) dispatchBroadcast(ctx context.Context, topic string, data any) error {
	if c == nil {
		return live.ErrNoEventHandler
	}
	fn, ok := c.broadcasts[topic]
	if !ok {
		return fmt.Errorf("component %q missing broadcast handler for %q: %w", c.id, topic, live.ErrNoEventHandler)
	}
	return fn(ctx, c.newContext(), data)
}

func (c *Component[S]) dispatchParams(ctx context.Context, params live.Params) error {
	if c == nil {
		return nil
	}
	cc := c.newContext()
	for _, fn := range slices.Clone(c.paramsHandlers) {
		if err := fn(ctx, cc, params); err != nil {
			return err
		}
	}
	return nil
}

func (c *Component[S]) hasBroadcast(topic string) bool {
	if c == nil {
		return false
	}
	_, ok := c.broadcasts[topic]
	return ok
}

func (c *Component[S]) hasSelf(event string) bool {
	if c == nil {
		return false
	}
	_, ok := c.selfs[event]
	return ok
}

func (c *Component[S]) hasParams() bool {
	return c != nil && len(c.paramsHandlers) > 0
}

func (c *Component[S]) render(w io.Writer, rc *live.RenderContext) error {
	if c == nil {
		return nil
	}
	if c.renderer == nil {
		return live.ErrNoRenderer
	}
	var uploads live.UploadContext
	var sock *live.Socket
	if rc != nil {
		uploads = rc.Uploads
		sock = rc.Socket
	}
	return c.renderer(w, RenderContext[S]{
		ID:      c.id,
		State:   c.State(),
		Uploads: uploads,
		Socket:  sock,
		rc:      rc,
	})
}

func (c *Component[S]) context() context.Context {
	if c == nil {
		return nil
	}
	c.stateMu.RLock()
	ctx := c.ctx
	c.stateMu.RUnlock()
	return ctx
}

func (c *Component[S]) cancelContext() {
	if c == nil {
		return
	}
	c.stateMu.RLock()
	cancel := c.cancel
	c.stateMu.RUnlock()
	if cancel != nil {
		cancel()
	}
}

func (c *Component[S]) isMounted() bool {
	if c == nil {
		return false
	}
	c.stateMu.RLock()
	m := c.mounted
	c.stateMu.RUnlock()
	return m
}

// WithState sets the initial component state before Mount runs.
func WithState[S any](initial S) Option[S] {
	return func(c *Component[S]) error {
		c.state = initial
		return nil
	}
}

// WithMount sets the mount lifecycle handler that returns the initial state S.
// The returned value replaces the component's state when mount succeeds; if
// WithMount mutates state via c.Update or child notifications, return c.State().
func WithMount[S any](fn func(ctx context.Context, c *Context[S]) (S, error)) Option[S] {
	return func(c *Component[S]) error {
		if fn == nil {
			return errors.New("mount handler cannot be nil")
		}
		c.onMount = fn
		return nil
	}
}

// WithUnmount sets the unmount lifecycle handler called when a WebSocket
// disconnects or the component is dynamically unmounted. It does not run for
// HTTP GET renders, so long-lived resources should only be acquired when
// c.Connected() is true.
func WithUnmount[S any](fn func(c *Context[S]) error) Option[S] {
	return func(c *Component[S]) error {
		if fn == nil {
			return errors.New("unmount handler cannot be nil")
		}
		c.onUnmount = fn
		return nil
	}
}

// WithEvent registers a component-scoped client event handler.
func WithEvent[S any](event string, fn func(ctx context.Context, c *Context[S], p live.Params) error) Option[S] {
	return func(c *Component[S]) error {
		if event == "" {
			return errors.New("event name cannot be empty")
		}
		if fn == nil {
			return fmt.Errorf("event handler for %q cannot be nil", event)
		}
		c.events[event] = fn
		return nil
	}
}

// WithSelf registers a handler for component-scoped Self events as well as
// synchronous Send, SendID, and NotifyParent calls.
func WithSelf[S any](event string, fn func(ctx context.Context, c *Context[S], data any) error) Option[S] {
	return func(c *Component[S]) error {
		if event == "" {
			return errors.New("self event name cannot be empty")
		}
		if fn == nil {
			return fmt.Errorf("self handler for %q cannot be nil", event)
		}
		c.selfs[event] = fn
		return nil
	}
}

// WithSelfPayload registers a self handler that decodes payloads to P using
// live.DecodePayloadContext.
func WithSelfPayload[S any, P any](event string, fn func(ctx context.Context, c *Context[S], payload P) error) Option[S] {
	return func(c *Component[S]) error {
		if event == "" {
			return errors.New("self event name cannot be empty")
		}
		if fn == nil {
			return fmt.Errorf("self handler for %q cannot be nil", event)
		}
		c.selfs[event] = func(ctx context.Context, cc *Context[S], data any) error {
			payload, err := live.DecodePayloadContext[P](ctx, data)
			if err != nil {
				return err
			}
			return fn(ctx, cc, payload)
		}
		return nil
	}
}

// WithBroadcast subscribes the component to an unscoped broadcast topic.
// Broadcast payloads are shared concurrently across sockets and must be treated
// as read-only.
func WithBroadcast[S any](topic string, fn func(ctx context.Context, c *Context[S], data any) error) Option[S] {
	return func(c *Component[S]) error {
		if topic == "" {
			return errors.New("broadcast topic cannot be empty")
		}
		if fn == nil {
			return fmt.Errorf("broadcast handler for %q cannot be nil", topic)
		}
		c.broadcasts[topic] = fn
		return nil
	}
}

// WithBroadcastPayload subscribes the component to an unscoped broadcast topic
// and decodes payloads to P using live.DecodePayloadContext. Broadcast payloads
// are shared concurrently across sockets and must be treated as read-only.
func WithBroadcastPayload[S any, P any](topic string, fn func(ctx context.Context, c *Context[S], payload P) error) Option[S] {
	return func(c *Component[S]) error {
		if topic == "" {
			return errors.New("broadcast topic cannot be empty")
		}
		if fn == nil {
			return fmt.Errorf("broadcast handler for %q cannot be nil", topic)
		}
		c.broadcasts[topic] = func(ctx context.Context, cc *Context[S], data any) error {
			payload, err := live.DecodePayloadContext[P](ctx, data)
			if err != nil {
				return err
			}
			return fn(ctx, cc, payload)
		}
		return nil
	}
}

// WithParams registers a URL parameter change handler. Runs on initial HTTP GET,
// WebSocket connect, and subsequent live-patch updates.
func WithParams[S any](fn func(ctx context.Context, c *Context[S], p live.Params) error) Option[S] {
	return func(c *Component[S]) error {
		if fn == nil {
			return errors.New("params handler cannot be nil")
		}
		c.paramsHandlers = append(c.paramsHandlers, fn)
		return nil
	}
}

// WithRender configures a custom render function for the component.
func WithRender[S any](fn func(w io.Writer, rc RenderContext[S]) error) Option[S] {
	return func(c *Component[S]) error {
		if fn == nil {
			return errors.New("render handler cannot be nil")
		}
		c.renderer = fn
		return nil
	}
}

// WithTemplate configures the component to execute a pre-parsed html/template
// with RenderContext[S].
func WithTemplate[S any](t *template.Template) Option[S] {
	return func(c *Component[S]) error {
		if t == nil {
			return errors.New("template cannot be nil")
		}
		c.renderer = templateRenderer[S](t)
		return nil
	}
}

// WithHTML parses layout once during component construction and renders it with
// RenderContext[S].
func WithHTML[S any](layout string) Option[S] {
	return func(c *Component[S]) error {
		t, err := template.New(c.id).Parse(layout)
		if err != nil {
			return fmt.Errorf("parse html template for component %q: %w", c.id, err)
		}
		c.renderer = templateRenderer[S](t)
		return nil
	}
}

func templateRenderer[S any](t *template.Template) func(io.Writer, RenderContext[S]) error {
	return func(w io.Writer, rc RenderContext[S]) error {
		return t.Execute(w, rc)
	}
}

// Context provides lifecycle, state, messaging, and child-management methods to
// component handlers.
type Context[S any] struct {
	comp *Component[S]
}

// ID returns the component's ID.
func (c *Context[S]) ID() string {
	return c.comp.ID()
}

// State returns a snapshot of the component's current state.
func (c *Context[S]) State() S {
	return c.comp.State()
}

// Set replaces the component's state.
func (c *Context[S]) Set(state S) {
	c.comp.stateMu.Lock()
	c.comp.state = state
	c.comp.stateMu.Unlock()
}

// Update atomically transforms the component's state under its state lock.
// fn must not call back into Context methods (such as State, Set, Update,
// Socket, Mount, Unmount, Self, Send, or Render) or perform slow I/O.
func (c *Context[S]) Update(fn func(state *S)) {
	if fn == nil {
		return
	}
	c.comp.stateMu.Lock()
	fn(&c.comp.state)
	c.comp.stateMu.Unlock()
}

// Socket returns the socket associated with this component's page, or nil if unmounted.
func (c *Context[S]) Socket() *live.Socket {
	c.comp.stateMu.RLock()
	p := c.comp.page
	c.stateMuUnlock()
	if p == nil {
		return nil
	}
	return p.socket
}

func (c *Context[S]) stateMuUnlock() {
	c.comp.stateMu.RUnlock()
}

// Connected reports whether the component's socket is connected over WebSocket.
func (c *Context[S]) Connected() bool {
	s := c.Socket()
	return s != nil && s.Connected()
}

// Event scopes an event name to this component instance.
func (c *Context[S]) Event(name string) string {
	return c.comp.Event(name)
}

// Render triggers a re-render of the component's socket. It returns
// ErrComponentNotMounted if the component is no longer mounted.
func (c *Context[S]) Render(ctx context.Context) error {
	s := c.Socket()
	if s == nil {
		return ErrComponentNotMounted
	}
	return s.Render(ctx)
}

func (c *Context[S]) currentPage() (*Page, string, error) {
	c.comp.stateMu.RLock()
	p := c.comp.page
	parentID := c.comp.parentID
	mounted := c.comp.mounted
	c.comp.stateMu.RUnlock()
	if !mounted || p == nil {
		return nil, "", ErrComponentNotMounted
	}
	return p, parentID, nil
}

func (c *Context[S]) requireActor() (*Page, string, error) {
	p, parentID, err := c.currentPage()
	if err != nil {
		return nil, "", err
	}
	if p.socket != nil && !p.socket.InActor() {
		return nil, "", ErrNotInActor
	}
	return p, parentID, nil
}

// Mount mounts child as a descendant of this component. Must run on the socket
// actor goroutine; returns ErrNotInActor otherwise.
func (c *Context[S]) Mount(child AnyComponent) error {
	p, _, err := c.requireActor()
	if err != nil {
		return err
	}
	return p.mountComponent(c.comp.id, child)
}

// Unmount recursively unmounts child (matching pointer identity) and cancels
// its scoped context. Must run on the socket actor goroutine; returns
// ErrNotInActor otherwise.
func (c *Context[S]) Unmount(child AnyComponent) error {
	if child == nil {
		return nil
	}
	p, _, err := c.requireActor()
	if err != nil {
		return err
	}
	return p.unmountExact(child)
}

// UnmountID recursively unmounts the component with id and cancels its scoped
// context. Must run on the socket actor goroutine; returns ErrNotInActor
// otherwise.
func (c *Context[S]) UnmountID(id string) error {
	p, _, err := c.requireActor()
	if err != nil {
		return err
	}
	return p.unmountComponent(id, false)
}

// Go runs fn in a goroutine scoped to this component's lifetime. It is a no-op
// during HTTP GET renders (!Connected()) or after unmount. When called during
// Mount, launch is deferred until the outermost mount succeeds. The context
// passed to fn does not carry the socket actor marker; use Self (or Render) to
// interact with the component tree from fn instead of Mount, Unmount, Send, or
// NotifyParent.
func (c *Context[S]) Go(fn func(ctx context.Context)) {
	if fn == nil || !c.Connected() {
		return
	}
	c.comp.stateMu.RLock()
	mounted := c.comp.mounted
	p := c.comp.page
	compCtx := c.comp.ctx
	c.comp.stateMu.RUnlock()
	if !mounted || p == nil || compCtx == nil || compCtx.Err() != nil {
		return
	}
	if p.deferGo(c.comp, compCtx, fn) {
		return
	}
	go fn(compCtx)
}

// Self dispatches a scoped event to this component via its socket.
func (c *Context[S]) Self(ctx context.Context, event string, data any) error {
	s := c.Socket()
	if s == nil {
		return ErrComponentNotMounted
	}
	return s.Self(ctx, c.Event(event), data)
}

// Send synchronously delivers event and data to target's WithSelf handler
// (matching pointer identity) within the same actor turn. Returns ErrNotInActor
// if called off the socket actor (use Self from Context.Go).
func (c *Context[S]) Send(ctx context.Context, target AnyComponent, event string, data any) error {
	if target == nil {
		return ErrComponentNotMounted
	}
	p, _, err := c.requireActor()
	if err != nil {
		return err
	}
	return p.sendExact(ctx, target, event, data)
}

// SendID synchronously delivers event and data to the mounted component with
// targetID within the same actor turn. Returns ErrNotInActor if called off the
// socket actor (use Self from Context.Go).
func (c *Context[S]) SendID(ctx context.Context, targetID, event string, data any) error {
	p, _, err := c.requireActor()
	if err != nil {
		return err
	}
	return p.sendTo(ctx, targetID, event, data)
}

// NotifyParent synchronously delivers event and data to this component's parent
// WithSelf handler within the same actor turn. Returns ErrNotInActor if called
// off the socket actor (use Self from Context.Go).
func (c *Context[S]) NotifyParent(ctx context.Context, event string, data any) error {
	p, parentID, err := c.requireActor()
	if err != nil {
		return err
	}
	if parentID == "" {
		return ErrNoParent
	}
	return p.sendTo(ctx, parentID, event, data)
}

// Broadcast publishes an unscoped topic message to all sockets on the engine.
// Broadcast payloads are shared concurrently across sockets and must be treated
// as read-only.
func (c *Context[S]) Broadcast(topic string, data any) error {
	s := c.Socket()
	if s == nil {
		return ErrComponentNotMounted
	}
	return s.Broadcast(topic, data)
}
