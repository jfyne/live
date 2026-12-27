package live

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/rs/xid"
	"golang.org/x/net/html"
)

const (
	// maxMessageBufferSize the maximum number of messages per socket in a buffer.
	// More than that wait in the backlog of the socket.
	maxMessageBufferSize = 16

	// maxMailboxSize limits queued actor tasks per socket so a slow or stuck
	// handler cannot grow memory without bound.
	maxMailboxSize = 1024

	// cookieSocketID name for a cookie which holds the current socket ID. It
	// is also the name of the URL query parameter the client sends it in.
	cookieSocketID = "_psid"

	// attrSocketID is the attribute on the body of a page which tells the
	// client the ID of the socket that rendered it.
	attrSocketID = "live-socket-id"

	// disconnectedTTL is how long the state of a page is kept while it has
	// no websocket.
	disconnectedTTL = 10 * time.Second

	// infiniteTTL
	infiniteTTL = 10_000 * (24 * time.Hour)
)

// broadcastEnqueueTimeout bounds how long an off-actor broadcast waits for
// space in a full socket mailbox before closing that socket as too slow.
var broadcastEnqueueTimeout = time.Second

type SocketID string

var (
	activeActorsBusy atomic.Int64
	activeActorGIDs  sync.Map // uint64 -> struct{}
)

// curGoroutineID parses the calling goroutine's ID from runtime.Stack without
// heap allocations. Returns 0 if the stack header format is unexpected.
func curGoroutineID() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	b := buf[:n]
	const prefix = "goroutine "
	if len(b) <= len(prefix) {
		return 0
	}
	for i := range len(prefix) {
		if b[i] != prefix[i] {
			return 0
		}
	}
	var id uint64
	found := false
	for _, c := range b[len(prefix):] {
		if c < '0' || c > '9' {
			break
		}
		id = id*10 + uint64(c-'0')
		found = true
	}
	if !found {
		return 0
	}
	return id
}

func inAnyActor() bool {
	if activeActorsBusy.Load() == 0 {
		return false
	}
	gid := curGoroutineID()
	if gid == 0 {
		return false
	}
	_, ok := activeActorGIDs.Load(gid)
	return ok
}

type enqueueResult int

const (
	enqueueOK enqueueResult = iota
	enqueueClosed
	enqueueFull
)

type actorMailbox struct {
	mu     sync.Mutex
	queue  []func(context.Context)
	wake   chan struct{}
	space  chan struct{}
	limit  int
	closed bool
}

func (m *actorMailbox) notifySpaceLocked() {
	if m.space != nil {
		close(m.space)
		m.space = nil
	}
}

func (m *actorMailbox) tryEnqueue(fn func(context.Context)) enqueueResult {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return enqueueClosed
	}
	if m.limit > 0 && len(m.queue) >= m.limit {
		m.mu.Unlock()
		return enqueueFull
	}
	m.queue = append(m.queue, fn)
	m.mu.Unlock()
	select {
	case m.wake <- struct{}{}:
	default:
	}
	return enqueueOK
}

func (m *actorMailbox) enqueueOrClose(fn func(context.Context)) (ok, overflowed bool) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return false, false
	}
	if m.limit > 0 && len(m.queue) >= m.limit {
		m.closed = true
		m.queue = nil
		m.notifySpaceLocked()
		m.mu.Unlock()
		return false, true
	}
	m.queue = append(m.queue, fn)
	m.mu.Unlock()
	select {
	case m.wake <- struct{}{}:
	default:
	}
	return true, false
}

func (m *actorMailbox) enqueueWait(ctx context.Context, done, actorDone <-chan struct{}, timeout time.Duration, fn func(context.Context)) (enqueueResult, error) {
	var timer *time.Timer
	var timerC <-chan time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return enqueueClosed, nil
		}
		if m.limit <= 0 || len(m.queue) < m.limit {
			m.queue = append(m.queue, fn)
			m.mu.Unlock()
			select {
			case m.wake <- struct{}{}:
			default:
			}
			return enqueueOK, nil
		}
		if m.space == nil {
			m.space = make(chan struct{})
		}
		spaceCh := m.space
		m.mu.Unlock()

		if timeout > 0 && timer == nil {
			timer = time.NewTimer(timeout)
			timerC = timer.C
		}
		select {
		case <-spaceCh:
		case <-done:
			return enqueueClosed, nil
		case <-actorDone:
			return enqueueClosed, nil
		case <-ctx.Done():
			return enqueueFull, ctx.Err()
		case <-timerC:
			return enqueueFull, nil
		}
	}
}

func (m *actorMailbox) pop() (func(context.Context), bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.queue) == 0 {
		return nil, false
	}
	fn := m.queue[0]
	m.queue[0] = nil
	m.queue = m.queue[1:]
	if len(m.queue) == 0 {
		m.queue = nil
	}
	m.notifySpaceLocked()
	return fn, true
}

func (m *actorMailbox) close() {
	m.mu.Lock()
	m.closed = true
	m.queue = nil
	m.notifySpaceLocked()
	m.mu.Unlock()
}

func (m *actorMailbox) stats() (length, limit int) {
	m.mu.Lock()
	length = len(m.queue)
	limit = m.limit
	m.mu.Unlock()
	return length, limit
}

// Socket describes a socket from the outside.
type Socket struct {
	id SocketID

	engine        *Engine
	connected     bool
	currentRender *html.Node
	renderMu      sync.Mutex
	// canSync is set when the client understands the Sync patch action.
	canSync   bool
	msgs      chan Event
	closeSlow func()

	uploadMu      sync.Mutex
	uploadConfigs []*UploadConfig
	uploads       UploadContext

	mailbox          actorMailbox
	useActor         atomic.Bool
	actorStarted     atomic.Bool
	actorGID         atomic.Uint64
	actorBusy        atomic.Bool
	actorCloseStatus atomic.Int32
	pendingMount     atomic.Bool
	unmountMu        sync.Mutex
	actorMu          sync.Mutex
	actorStopped     bool
	actorCtx         context.Context
	actorCancel      context.CancelFunc
	// mounting and pendingGo are guarded by actorMu.
	mounting  bool
	pendingGo []func(context.Context)
	done      chan struct{}
	doneOnce  sync.Once

	// stateMu guards the state of this socket in the store.
	stateMu      sync.Mutex
	stateDeleted bool

	// backlog holds messages that don't fit in msgs.
	backlog backlog

	// Lightweight read-only telemetry read by Snapshot().
	connectedAt        time.Time
	eventsHandled      atomic.Uint64
	selfHandled        atomic.Uint64
	renders            atomic.Uint64
	messagesSent       atomic.Uint64
	lastRenderNs       atomic.Int64
	lastActivityUnixNs atomic.Int64
}

// Render executes the template, computes a diff against the previous render,
// sends any patches to the client, and updates the stored render tree.
// It is safe for concurrent use.
//
// When called from another socket's actor goroutine, the render is queued
// asynchronously to avoid cross-socket deadlocks (returning ErrMailboxFull if
// the target mailbox is full). A handler must not wait synchronously for a
// goroutine it spawned that calls Render on the same socket.
func (s *Socket) Render(ctx context.Context) error {
	if !s.useActor.Load() || s.onActorGoroutine() {
		return s.renderDirect(ctx)
	}
	if inAnyActor() {
		switch s.mailbox.tryEnqueue(func(aCtx context.Context) {
			if err := s.renderDirect(aCtx); err != nil {
				slog.Error("socket render error", "err", err)
			}
		}) {
		case enqueueOK:
			return nil
		case enqueueFull:
			return ErrMailboxFull
		default:
			return ErrNoSocket
		}
	}
	var renderErr error
	if err := s.do(ctx, func(aCtx context.Context) {
		renderErr = s.renderDirect(aCtx)
	}); err != nil {
		return err
	}
	return renderErr
}

func (s *Socket) renderDirect(ctx context.Context) error {
	start := time.Now()
	s.renderMu.Lock()
	defer s.renderMu.Unlock()
	render, err := renderSocket(ctx, s.engine, s)
	if err != nil {
		return err
	}
	s.updateRender(render)
	now := time.Now()
	s.renders.Add(1)
	s.lastRenderNs.Store(now.Sub(start).Nanoseconds())
	s.lastActivityUnixNs.Store(now.UnixNano())
	if s.engine != nil {
		s.engine.totalRenders.Add(1)
	}
	return nil
}

// NewID returns a new ID.
func NewID() string {
	return xid.New().String()
}

// NewSocketFromRequest creates a new default socket from a request.
func NewSocketFromRequest(ctx context.Context, e *Engine, r *http.Request) (*Socket, error) {
	sockID, err := socketIDFromReq(r)
	if err != nil {
		return nil, fmt.Errorf("socket id not found: %w", err)
	}

	existingSock, err := e.GetSocket(sockID)
	if err == nil {
		return existingSock, nil
	}

	return NewSocket(ctx, e, sockID), nil
}

// takeSocketID moves the socket ID a page sent in its URL to the context of the
// request, so that handlers only see the query parameters of the page.
func takeSocketID(r *http.Request) *http.Request {
	if r == nil || r.URL == nil || r.URL.RawQuery == "" {
		return r
	}
	parts := strings.Split(r.URL.RawQuery, "&")
	kept := make([]string, 0, len(parts))
	var id string
	changed := false
	for _, param := range parts {
		rawKey, rawVal, _ := strings.Cut(param, "=")
		key, err := url.QueryUnescape(rawKey)
		if err == nil && key == cookieSocketID {
			changed = true
			if id == "" && rawVal != "" {
				if val, err := url.QueryUnescape(rawVal); err == nil && val != "" {
					id = val
				}
			}
			continue
		}
		kept = append(kept, param)
	}
	if !changed {
		return r
	}
	if id != "" {
		r = r.WithContext(context.WithValue(r.Context(), socketIDKey, SocketID(id)))
	}
	u := *r.URL
	u.RawQuery = strings.Join(kept, "&")
	r.URL = &u
	return r
}

// renderPage writes a page with the ID of its socket on the body. The ID is
// not left in the tree, as later renders are compared to it.
func renderPage(w io.Writer, page *html.Node, id SocketID) error {
	body := findBody(page)
	if body == nil {
		return html.Render(w, page)
	}
	attr := body.Attr
	defer func() { body.Attr = attr }()
	body.Attr = append(slices.Clone(attr), html.Attribute{Key: attrSocketID, Val: string(id)})
	return html.Render(w, page)
}

func findBody(node *html.Node) *html.Node {
	if node == nil {
		return nil
	}
	if node.Type == html.ElementNode && node.Data == "body" {
		return node
	}
	for c := node.FirstChild; c != nil; c = c.NextSibling {
		if body := findBody(c); body != nil {
			return body
		}
	}
	return nil
}

func socketIDFromReq(r *http.Request) (SocketID, error) {
	// The ID of the page itself comes first, as all the tabs of a browser
	// share the cookie.
	if id, ok := r.Context().Value(socketIDKey).(SocketID); ok {
		return id, nil
	}
	if id := r.URL.Query().Get(cookieSocketID); id != "" {
		return SocketID(id), nil
	}

	c, err := r.Cookie(cookieSocketID)
	if err == nil && c.Value != "" {
		return SocketID(c.Value), nil
	}

	v := r.FormValue(cookieSocketID)
	if v != "" {
		return SocketID(v), nil
	}

	return "", fmt.Errorf("socket id not found in cookie or form data")
}

func newSocket(e *Engine, withID SocketID) *Socket {
	now := time.Now()
	s := &Socket{
		id:            withID,
		engine:        e,
		connected:     withID != "",
		connectedAt:   now,
		closeSlow:     func() {},
		uploadConfigs: []*UploadConfig{},
		msgs:          make(chan Event, maxMessageBufferSize),
		mailbox:       actorMailbox{wake: make(chan struct{}, 1), limit: maxMailboxSize},
		done:          make(chan struct{}),
	}
	s.lastActivityUnixNs.Store(now.UnixNano())
	if withID == "" {
		s.id = SocketID(NewID())
	}
	return s
}

// NewSocket creates a new default socket.
func NewSocket(ctx context.Context, e *Engine, withID SocketID) *Socket {
	s := newSocket(e, withID)
	s.startActor(ctx)
	return s
}

func (s *Socket) WriteFlashCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieSocketID,
		Value:    string(s.id),
		Path:     "/",
		HttpOnly: false,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   1,
	})
}

// ID gets the socket ID.
func (s *Socket) ID() SocketID {
	return s.id
}

// Assigns returns the data currently assigned to this
// socket.
func (s *Socket) Assigns() any {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.stateDeleted {
		return nil
	}
	state, _ := s.engine.socketStateStore.Get(s.id)
	return state.Data
}

// Assign sets data to this socket. This will happen automatically
// if you return data from an `EventHander`.
func (s *Socket) Assign(data any) {
	if _, keep := data.(keepStateType); keep {
		return
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.stateDeleted {
		return
	}
	state, _ := s.engine.socketStateStore.Get(s.id)
	state.Data = data
	ttl := disconnectedTTL
	if s.connected {
		ttl = infiniteTTL
	}
	s.engine.socketStateStore.Set(s.id, state, ttl)
}

// Update atomically transforms the socket's stored state under its state lock.
// fn must not call back into Socket methods that acquire the state lock or
// perform slow I/O, Broadcast, Self, or Render.
func (s *Socket) Update(fn func(any) any) {
	if fn == nil {
		return
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.stateDeleted {
		return
	}
	state, _ := s.engine.socketStateStore.Get(s.id)
	state.Data = fn(state.Data)
	ttl := disconnectedTTL
	if s.connected {
		ttl = infiniteTTL
	}
	s.engine.socketStateStore.Set(s.id, state, ttl)
}

// Go starts a background goroutine scoped to this socket's lifetime.
// It is a no-op during HTTP GET renders (!Connected()). When called during
// MountHandler, launch is deferred until initial mount state is committed.
func (s *Socket) Go(fn func(ctx context.Context)) {
	if fn == nil || !s.connected {
		return
	}
	s.actorMu.Lock()
	if s.mounting {
		s.pendingGo = append(s.pendingGo, fn)
		s.actorMu.Unlock()
		return
	}
	actorCtx := s.actorCtx
	s.actorMu.Unlock()
	if actorCtx == nil || actorCtx.Err() != nil {
		return
	}
	go fn(actorCtx)
}

func (s *Socket) beginMount() {
	s.actorMu.Lock()
	s.mounting = true
	s.pendingGo = nil
	s.actorMu.Unlock()
}

func (s *Socket) flushPendingGo() {
	s.actorMu.Lock()
	s.mounting = false
	pending := s.pendingGo
	s.pendingGo = nil
	actorCtx := s.actorCtx
	s.actorMu.Unlock()
	if len(pending) == 0 || actorCtx == nil || actorCtx.Err() != nil {
		return
	}
	for _, fn := range pending {
		go fn(actorCtx)
	}
}

func (s *Socket) discardPendingGo() {
	s.actorMu.Lock()
	s.mounting = false
	s.pendingGo = nil
	s.actorMu.Unlock()
}

// deleteState marks this socket deleted and, when remove is true, removes its
// state from the store. The socket can't read or write state after that, as a
// new connection may have its ID.
func (s *Socket) deleteState(remove bool) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.stateDeleted {
		return
	}
	s.stateDeleted = true
	if remove && s.engine != nil && s.engine.socketStateStore != nil {
		s.engine.socketStateStore.Delete(s.id)
	}
}

// Connected returns if this socket is connected via the websocket.
func (s *Socket) Connected() bool {
	return s.connected
}

func (s *Socket) onActorGoroutine() bool {
	if !s.actorBusy.Load() {
		return false
	}
	gid := s.actorGID.Load()
	return gid != 0 && curGoroutineID() == gid
}

func (s *Socket) inActor() bool {
	return s.onActorGoroutine()
}

// InActor reports whether the caller is executing on this socket's actor
// goroutine (or on a socket that does not run an actor loop, such as during an
// HTTP GET render). It checks the calling goroutine ID rather than ctx.
func (s *Socket) InActor() bool {
	if s == nil {
		return false
	}
	if !s.useActor.Load() || !s.connected {
		return true
	}
	return s.onActorGoroutine()
}

func (s *Socket) setActorCloseStatus(code websocket.StatusCode) {
	s.actorCloseStatus.CompareAndSwap(0, int32(code))
}

func (s *Socket) closeStatus() websocket.StatusCode {
	if code := websocket.StatusCode(s.actorCloseStatus.Load()); code != 0 {
		return code
	}
	return websocket.StatusGoingAway
}

func (s *Socket) overflowActor() {
	s.setActorCloseStatus(websocket.StatusPolicyViolation)
	if s.engine != nil {
		s.engine.totalOverflows.Add(1)
	}
	s.actorMu.Lock()
	s.actorStopped = true
	cancel := s.actorCancel
	started := s.actorStarted.Load()
	s.actorMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if !started {
		s.closeDone()
	}
	go s.closeSlow()
}

func (s *Socket) enqueueOrOverflow(fn func(context.Context)) bool {
	ok, overflowed := s.mailbox.enqueueOrClose(fn)
	if overflowed {
		s.overflowActor()
	}
	return ok
}

func (s *Socket) runWithUnmountOwner(fn func()) {
	if s.onActorGoroutine() {
		fn()
		return
	}
	s.unmountMu.Lock()
	defer s.unmountMu.Unlock()
	s.actorGID.Store(curGoroutineID())
	s.actorBusy.Store(true)
	defer func() {
		s.actorBusy.Store(false)
		s.actorGID.Store(0)
	}()
	fn()
}

func (s *Socket) closeDone() {
	if s.done != nil {
		s.doneOnce.Do(func() { close(s.done) })
	}
}

func (s *Socket) startActor(ctx context.Context) {
	s.actorMu.Lock()
	if s.actorStarted.Load() || s.actorStopped {
		s.actorMu.Unlock()
		return
	}
	actorCtx, actorCancel := context.WithCancel(ctx)
	s.actorCtx = actorCtx
	s.actorCancel = actorCancel
	s.useActor.Store(true)
	s.actorStarted.Store(true)
	s.actorMu.Unlock()
	go s.operate(actorCtx)
}

func (s *Socket) cancelActor() {
	s.actorMu.Lock()
	cancel := s.actorCancel
	s.actorMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Socket) stopActor() {
	onSelf := s.onActorGoroutine()
	s.actorMu.Lock()
	s.actorStopped = true
	cancel := s.actorCancel
	started := s.actorStarted.Load()
	s.actorMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.mailbox.close()
	if started {
		if !onSelf {
			<-s.done
		}
	} else {
		s.closeDone()
	}
}

func (s *Socket) do(ctx context.Context, fn func(context.Context)) error {
	if s.inActor() || !s.useActor.Load() {
		fn(ctx)
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-s.done:
		return ErrNoSocket
	default:
	}
	s.actorMu.Lock()
	actorCtx := s.actorCtx
	s.actorMu.Unlock()
	var actorDone <-chan struct{}
	if actorCtx != nil {
		actorDone = actorCtx.Done()
	}
	done := make(chan struct{})
	var panicked bool
	res, err := s.mailbox.enqueueWait(ctx, s.done, actorDone, -1, func(aCtx context.Context) {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				panicked = true
				panic(r)
			}
		}()
		fn(aCtx)
	})
	if err != nil {
		return err
	}
	if res != enqueueOK {
		return ErrNoSocket
	}
	select {
	case <-done:
		if panicked {
			return errors.New("socket actor task panicked")
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-actorDone:
		return ErrNoSocket
	case <-s.done:
		return ErrNoSocket
	}
}

// Self sends an event to this socket itself. Will be handled in the
// handlers HandleSelf function.
//
// When called from inside any socket's actor goroutine (for example inside an
// event, params, or self handler), the event is queued asynchronously so
// neither same-socket nor cross-socket calls can deadlock. If the target
// mailbox is full, Self returns ErrMailboxFull without discarding already
// accepted work or closing the socket. External callers (including goroutines
// started from a handler that reuse its ctx) wait until the event has been
// processed or ctx/socket ends. A handler must not wait synchronously for a
// goroutine it spawned that calls Self on the same socket.
func (s *Socket) Self(ctx context.Context, event string, data any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-s.done:
		return ErrNoSocket
	default:
	}
	msg := Event{T: event, SelfData: data}
	if !s.useActor.Load() {
		s.engine.self(ctx, s, msg)
		return nil
	}
	if s.inActor() || inAnyActor() {
		switch s.mailbox.tryEnqueue(func(aCtx context.Context) {
			s.engine.self(aCtx, s, msg)
		}) {
		case enqueueOK:
			return nil
		case enqueueFull:
			return ErrMailboxFull
		default:
			return ErrNoSocket
		}
	}
	return s.do(ctx, func(aCtx context.Context) {
		s.engine.self(aCtx, s, msg)
	})
}

func (s *Socket) operate(ctx context.Context) {
	// Register closeDone before actorGID/activeActorGIDs cleanup so LIFO defer
	// order always clears the actor ID before waiters on s.done wake up.
	defer s.closeDone()
	defer s.mailbox.close()
	gid := curGoroutineID()
	s.actorGID.Store(gid)
	if gid != 0 {
		activeActorGIDs.Store(gid, struct{}{})
		defer activeActorGIDs.Delete(gid)
	}
	defer s.actorGID.Store(0)
	for {
		for {
			if ctx.Err() != nil {
				return
			}
			fn, ok := s.mailbox.pop()
			if !ok {
				break
			}
			s.runTask(ctx, fn)
		}
		select {
		case <-s.mailbox.wake:
		case <-ctx.Done():
			return
		}
	}
}

func (s *Socket) runTask(actorCtx context.Context, fn func(context.Context)) {
	s.actorBusy.Store(true)
	activeActorsBusy.Add(1)
	defer func() {
		activeActorsBusy.Add(-1)
		s.actorBusy.Store(false)
		if rec := recover(); rec != nil {
			slog.Error("socket actor panic", "socket", s.ID(), "panic", rec, "stack", string(debug.Stack()))
			s.setActorCloseStatus(websocket.StatusInternalError)
			s.cancelActor()
		}
	}()
	fn(actorCtx)
}

// Broadcast asynchronously sends an event to all sockets on this same engine.
// Broadcast handlers run concurrently across sockets and share data, so
// payloads must be treated as read-only.
func (s *Socket) Broadcast(event string, data any) error {
	return s.engine.Broadcast(event, data)
}

// Send an event to this socket's client, to be handled there.
func (s *Socket) Send(event string, data any, options ...EventConfig) error {
	payload, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("could not encode data for send: %w", err)
	}
	msg := Event{T: event, Data: payload}
	for _, o := range options {
		if err := o(&msg); err != nil {
			return fmt.Errorf("could not configure event: %w", err)
		}
	}
	s.messagesSent.Add(1)
	s.lastActivityUnixNs.Store(time.Now().UnixNano())
	if _, overflowed := s.backlog.send(s.msgs, msg); overflowed {
		if s.engine != nil {
			s.engine.totalOverflows.Add(1)
		}
		go s.closeSlow()
	}
	return nil
}

// PatchURL sends an event to the client to update the
// query params in the URL.
func (s *Socket) PatchURL(values url.Values) {
	s.Send(EventParams, values.Encode())
}

// Redirect sends a redirect event to the client. This will trigger the browser to
// redirect to a URL.
func (s *Socket) Redirect(u *url.URL) {
	if u == nil {
		return
	}
	s.Send(EventRedirect, u.String())
}

// AllowUploads indicates that his socket should accept uploads.
func (s *Socket) AllowUploads(config *UploadConfig) {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	s.uploadConfigs = append(s.uploadConfigs, config)
}

// UploadConfigs returns the configs for this socket.
func (s *Socket) UploadConfigs() []*UploadConfig {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	out := make([]*UploadConfig, len(s.uploadConfigs))
	copy(out, s.uploadConfigs)
	return out
}

// Uploads returns the sockets uploads.
func (s *Socket) Uploads() UploadContext {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	out := make(UploadContext, len(s.uploads))
	for k, v := range s.uploads {
		cp := make([]*Upload, len(v))
		for i, u := range v {
			if u == nil {
				continue
			}
			clone := *u
			clone.Errors = slices.Clone(u.Errors)
			cp[i] = &clone
		}
		out[k] = cp
	}
	return out
}

// AssignUpload sets uploads to this socket.
func (s *Socket) AssignUpload(config string, upload *Upload) {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	if s.uploads == nil {
		s.uploads = map[string][]*Upload{}
	}
	if _, ok := s.uploads[config]; !ok {
		s.uploads[config] = []*Upload{}
	}
	if upload.Name != "" {
		for idx, u := range s.uploads[config] {
			if u.Name == upload.Name {
				s.uploads[config][idx] = upload
				return
			}
		}
	}
	s.uploads[config] = append(s.uploads[config], upload)
}

// ClearUploads clears this sockets upload map.
func (s *Socket) ClearUploads() {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	s.uploads = map[string][]*Upload{}
}

// ClearUpload clears a specific upload from this socket.
func (s *Socket) ClearUpload(config string, upload *Upload) {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	if s.uploads == nil {
		return
	}
	if _, ok := s.uploads[config]; !ok {
		return
	}
	for idx, u := range s.uploads[config] {
		if u == upload || (upload.Name != "" && u.Name == upload.Name) {
			s.uploads[config] = slices.Delete(s.uploads[config], idx, idx+1)
			return
		}
	}
}

// latestRender returns the last render result of this socket.
func (s *Socket) latestRender() *html.Node {
	return s.currentRender
}

// saveRender keeps the page that was served over HTTP, so that the websocket
// that follows can be sent what has changed since.
func (s *Socket) saveRender(page []byte) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.stateDeleted {
		return
	}
	state, _ := s.engine.socketStateStore.Get(s.id)
	state.Render = page
	s.engine.socketStateStore.Set(s.id, state, disconnectedTTL)
}

// restoreRender makes the page saved for this socket its last render and
// returns it. That works once: from then on the client has been sent updates,
// and after a disconnect there is no telling which of them arrived.
func (s *Socket) restoreRender() []byte {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.stateDeleted {
		return nil
	}
	state, err := s.engine.socketStateStore.Get(s.id)
	if err != nil || len(state.Render) == 0 {
		return nil
	}
	page := state.Render
	state.Render = nil
	s.engine.socketStateStore.Set(s.id, state, infiniteTTL)

	render, err := html.Parse(bytes.NewReader(page))
	if err != nil {
		return nil
	}
	s.updateRender(render)
	return page
}

// updateRender replaces the last render result of this socket.
func (s *Socket) updateRender(render *html.Node) {
	s.currentRender = render
}

// Messages returns a channel of event messages sent and received by this socket.
func (s *Socket) Messages() chan Event {
	return s.msgs
}

// assignWS connect a web socket to a socket.
func (s *Socket) assignWS(ws *websocket.Conn) {
	s.closeSlow = func() {
		ws.Close(websocket.StatusPolicyViolation, "socket too slow to keep up with messages")
	}
}
