package live

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/net/html"
	"golang.org/x/time/rate"
)

// disconnectDrainTimeout bounds how long _serveWS waits for already-received
// client events to finish after the websocket read loop terminates.
var disconnectDrainTimeout = 5 * time.Second

// EngineConfig applies configuration to an engine.
type EngineConfig func(e *Engine) error

// WithWebsocketAcceptOptions apply websocket accept options to the HTTP engine.
func WithWebsocketAcceptOptions(options *websocket.AcceptOptions) EngineConfig {
	return func(e *Engine) error {
		e.acceptOptions = options
		return nil
	}
}

// WithSocketStateStore set the engines socket state store.
func WithSocketStateStore(sss SocketStateStore) EngineConfig {
	return func(e *Engine) error {
		e.socketStateStore = sss
		return nil
	}
}

func WithWebsocketMaxMessageSize(n int64) EngineConfig {
	return func(e *Engine) error {
		n = max(n, -1)
		e.MaxMessageSize = n
		return nil
	}
}

// BroadcastHandler a way for processes to communicate.
type BroadcastHandler func(ctx context.Context, e *Engine, msg Event)

// Engine handles live inner workings.
type Engine struct {
	// Handler implements all the developer defined logic.
	Handler *Handler

	// BroadcastLimiter limit broadcast ratehandler.
	BroadcastLimiter *rate.Limiter
	// broadcast handle a broadcast.
	BroadcastHandler BroadcastHandler

	// socket handling channels.
	addSocketC      chan engineAddSocket
	getSocketC      chan engineGetSocket
	deleteSocketC   chan engineDeleteSocket
	iterateSocketsC chan engineIterateSockets
	done            chan struct{}

	// IgnoreFaviconRequest setting to ignore requests for /favicon.ico.
	IgnoreFaviconRequest bool

	// MaxUploadSize the maximum upload size in bytes to allow. This defaults
	// too 100MB.
	MaxUploadSize int64

	// MaxMessageSize is the maximum size of websocket messages before they are rejected. Defaults to 32K (32768). Can be set to -1 to disable.
	MaxMessageSize int64

	// UploadStagingLocation where uploads are stored before they are consumed. This defaults
	// too the default OS temp directory.
	UploadStagingLocation string

	acceptOptions    *websocket.AcceptOptions
	socketStateStore SocketStateStore

	// Atomic aggregate telemetry read by Snapshot().
	totalConnections atomic.Uint64
	totalDisconnects atomic.Uint64
	totalEvents      atomic.Uint64
	totalSelfEvents  atomic.Uint64
	totalRenders     atomic.Uint64
	totalBroadcasts  atomic.Uint64
	totalOverflows   atomic.Uint64
}

type engineAddSocket struct {
	Socket *Socket
	// unique refuses the socket if its ID is already in use.
	unique bool
	resp   chan bool
}

type engineGetSocket struct {
	ID   SocketID
	resp chan *Socket
	err  chan error
}

type engineDeleteSocket struct {
	Socket *Socket
	// release frees the ID. Until then it stays in use, although the socket
	// can no longer be found.
	release bool
	resp    chan bool
}

type engineIterateSockets struct {
	resp chan []*Socket
}

func (e *Engine) operate(ctx context.Context) {
	if e.done != nil {
		defer close(e.done)
	}
	socketMap := map[SocketID]*Socket{}
	// IDs of sockets that are being deleted.
	deleting := map[SocketID]int{}
	for {
		select {
		case op := <-e.addSocketC:
			_, inUse := socketMap[op.Socket.ID()]
			if op.unique && (inUse || deleting[op.Socket.ID()] > 0) {
				op.resp <- false
				continue
			}
			socketMap[op.Socket.ID()] = op.Socket
			e.totalConnections.Add(1)
			op.resp <- true
		case op := <-e.getSocketC:
			s, ok := socketMap[op.ID]
			if !ok {
				op.err <- ErrNoSocket
				continue
			}
			op.resp <- s
		case op := <-e.deleteSocketC:
			id := op.Socket.ID()
			if op.release {
				if deleting[id] <= 1 {
					delete(deleting, id)
				} else {
					deleting[id]--
				}
				op.resp <- true
			} else if cur, ok := socketMap[id]; ok && cur == op.Socket {
				delete(socketMap, id)
				deleting[id]++
				e.totalDisconnects.Add(1)
				op.resp <- true
			} else {
				op.resp <- false
			}
		case op := <-e.iterateSocketsC:
			op.resp <- slices.Collect(maps.Values(socketMap))
		case <-ctx.Done():
			return
		}
	}
}

// NewHttpHandler serve the handler.
func NewHttpHandler(ctx context.Context, h *Handler, configs ...EngineConfig) *Engine {
	const maxUploadSize = 100 * 1024 * 1024
	e := &Engine{
		BroadcastLimiter: rate.NewLimiter(rate.Every(time.Millisecond*100), 8),
		BroadcastHandler: func(ctx context.Context, h *Engine, msg Event) {
			h.self(ctx, nil, msg)
		},
		IgnoreFaviconRequest: true,
		MaxUploadSize:        maxUploadSize,
		MaxMessageSize:       32768,
		Handler:              h,
		addSocketC:           make(chan engineAddSocket),
		getSocketC:           make(chan engineGetSocket),
		deleteSocketC:        make(chan engineDeleteSocket),
		iterateSocketsC:      make(chan engineIterateSockets),
		done:                 make(chan struct{}),
	}
	for _, conf := range configs {
		if err := conf(e); err != nil {
			slog.Warn(fmt.Sprintf("could not apply config to engine: %s", err))
		}
	}
	if e.socketStateStore == nil {
		e.socketStateStore = NewMemorySocketStateStore(ctx)
	}
	go e.operate(ctx)
	return e
}

// Broadcast asynchronously enqueues a message to all sockets connected to this
// engine. Handlers across sockets run concurrently and receive the same data
// value, so payloads must be treated as read-only.
func (e *Engine) Broadcast(event string, data any) error {
	ev := Event{T: event, SelfData: data}
	ctx := context.Background()
	if e.BroadcastLimiter != nil {
		if err := e.BroadcastLimiter.Wait(ctx); err != nil {
			return err
		}
	}
	e.BroadcastHandler(ctx, e, ev)
	e.totalBroadcasts.Add(1)
	return nil
}

// self sends a message to the socket on this engine.
func (e *Engine) self(ctx context.Context, sock *Socket, msg Event) {
	// If the socket is nil, this is broadcast message.
	if sock == nil {
		op := engineIterateSockets{resp: make(chan []*Socket, 1)}
		select {
		case e.iterateSocketsC <- op:
		case <-e.done:
			return
		}
		select {
		case sockets := <-op.resp:
			makeTask := func(s *Socket) func(context.Context) {
				return func(aCtx context.Context) {
					if err := e.hasSocket(s); err != nil {
						return
					}
					e.handleEmittedEvent(aCtx, s, msg)
				}
			}
			var full []*Socket
			for _, socket := range sockets {
				s := socket
				task := makeTask(s)
				if !s.useActor.Load() {
					task(context.Background())
					continue
				}
				if s.mailbox.tryEnqueue(task) == enqueueFull {
					full = append(full, s)
				}
			}
			if len(full) == 0 {
				return
			}
			if inAnyActor() {
				for _, s := range full {
					s.enqueueOrOverflow(makeTask(s))
				}
				return
			}
			deadline := time.Now().Add(broadcastEnqueueTimeout)
			for _, s := range full {
				task := makeTask(s)
				remaining := time.Until(deadline)
				if remaining <= 0 {
					s.enqueueOrOverflow(task)
					continue
				}
				s.actorMu.Lock()
				actorCtx := s.actorCtx
				s.actorMu.Unlock()
				var actorDone <-chan struct{}
				if actorCtx != nil {
					actorDone = actorCtx.Done()
				}
				res, err := s.mailbox.enqueueWait(ctx, s.done, actorDone, remaining, task)
				if res == enqueueOK || res == enqueueClosed || err != nil {
					continue
				}
				s.enqueueOrOverflow(task)
			}
		case <-e.done:
			return
		}
	} else {
		if err := e.hasSocket(sock); err != nil {
			return
		}
		e.handleEmittedEvent(ctx, sock, msg)
	}
}

func (e *Engine) handleEmittedEvent(ctx context.Context, s *Socket, msg Event) {
	if err := e.handleSelf(ctx, msg.T, s, msg); err != nil {
		slog.Error("server event error", "err", err)
	}
	if err := s.Render(ctx); err != nil {
		slog.Error("socket render error", "err", err)
	}
}

// AddSocket add a socket to the engine.
func (e *Engine) AddSocket(sock *Socket) {
	e.addSocket(sock, false)
}

// addSocket adds a socket to the engine and reports if it did. When unique is
// set a socket whose ID is already in use is not added.
func (e *Engine) addSocket(sock *Socket, unique bool) bool {
	op := engineAddSocket{
		Socket: sock,
		unique: unique,
		resp:   make(chan bool, 1),
	}
	select {
	case e.addSocketC <- op:
	case <-e.done:
		return false
	}
	select {
	case ok := <-op.resp:
		return ok
	case <-e.done:
		return false
	}
}

// connectSocket registers a new socket for a websocket connection. Every
// connection gets its own socket. It keeps the ID its page was rendered with,
// unless there is none or another connection is using it, for example a
// duplicated tab, or the previous connection of a page that has reconnected
// before the server noticed it was gone.
//
// It also returns the HTML of the page the client is showing, if that is known.
func (e *Engine) connectSocket(ctx context.Context, r *http.Request, c *websocket.Conn, mountTask func(*Socket, context.Context)) (*Socket, []byte) {
	// Clients that send their ID in the URL are also the ones that can sync.
	_, canSync := ctx.Value(socketIDKey).(SocketID)

	if id, err := socketIDFromReq(r); err == nil {
		sock := newSocket(e, id)
		sock.assignWS(c)
		sock.canSync = canSync
		sock.useActor.Store(true)
		if mountTask != nil {
			sock.pendingMount.Store(true)
			sock.mailbox.tryEnqueue(func(aCtx context.Context) {
				mountTask(sock, aCtx)
			})
		}
		sock.renderMu.Lock()
		if e.addSocket(sock, true) {
			page := sock.restoreRender()
			sock.renderMu.Unlock()
			return sock, page
		}
		sock.renderMu.Unlock()
	}
	sock := newSocket(e, SocketID(NewID()))
	sock.assignWS(c)
	sock.canSync = canSync
	sock.useActor.Store(true)
	if mountTask != nil {
		sock.pendingMount.Store(true)
		sock.mailbox.tryEnqueue(func(aCtx context.Context) {
			mountTask(sock, aCtx)
		})
	}
	e.AddSocket(sock)
	return sock, nil
}

// GetSocket get a socket from a session.
func (e *Engine) GetSocket(ID SocketID) (*Socket, error) {
	op := engineGetSocket{
		ID:   ID,
		resp: make(chan *Socket, 1),
		err:  make(chan error, 1),
	}
	select {
	case e.getSocketC <- op:
	case <-e.done:
		return nil, ErrNoSocket
	}
	select {
	case s := <-op.resp:
		return s, nil
	case err := <-op.err:
		return nil, err
	case <-e.done:
		return nil, ErrNoSocket
	}
}

// DeleteSocket removes a socket from the engine.
//
// When called outside the socket's own actor goroutine, DeleteSocket cancels
// the actor context and waits for any currently running handler to return
// before running unmount hooks and releasing the socket ID. Callers must not
// hold a lock that a running handler needs.
func (e *Engine) DeleteSocket(sock *Socket) {
	removed := e.deleteSocket(sock, false)
	if removed {
		// Another connection may have the ID only when the state is gone, or it
		// would lose its own.
		defer e.deleteSocket(sock, true)
	}
	defer sock.deleteState(removed)
	sock.stopActor()
	if e.Handler != nil && !sock.pendingMount.Load() {
		sock.runWithUnmountOwner(func() {
			e.Handler.runUnmount(sock)
		})
	}
}

func (e *Engine) deleteSocket(sock *Socket, release bool) bool {
	op := engineDeleteSocket{
		Socket:  sock,
		release: release,
		resp:    make(chan bool, 1),
	}
	select {
	case e.deleteSocketC <- op:
	case <-e.done:
		return false
	}
	select {
	case ok := <-op.resp:
		return ok
	case <-e.done:
		return false
	}
}

// CallEvent route an event to the correct handler.
func (e *Engine) CallEvent(ctx context.Context, t string, sock *Socket, msg Event) error {
	handler, err := e.Handler.getEvent(t)
	var fb FallbackEventHandler
	if err != nil {
		fb = e.Handler.getFallbackEvent()
		if fb == nil {
			return err
		}
	}

	params, err := msg.Params()
	if err != nil {
		return fmt.Errorf("received message and could not extract params: %w", err)
	}

	var data any
	if fb != nil {
		data, err = fb(ctx, sock, t, params)
	} else {
		data, err = handler(ctx, sock, params)
	}
	if err != nil {
		return err
	}
	sock.Assign(data)
	sock.eventsHandled.Add(1)
	sock.lastActivityUnixNs.Store(time.Now().UnixNano())
	e.totalEvents.Add(1)

	return nil
}

// handleSelf route an event to the correct handler.
func (e *Engine) handleSelf(ctx context.Context, t string, sock *Socket, msg Event) error {
	handler, err := e.Handler.getSelf(t)
	var fb FallbackSelfHandler
	if err != nil {
		fb = e.Handler.getFallbackSelf()
		if fb == nil {
			return fmt.Errorf("no self event handler for %s: %w", t, ErrNoEventHandler)
		}
	}

	ctx = contextWithRawSelfData(ctx, msg.rawSelfData)
	var data any
	if fb != nil {
		data, err = fb(ctx, sock, t, msg.SelfData)
	} else {
		data, err = handler(ctx, sock, msg.SelfData)
	}
	if err != nil {
		return fmt.Errorf("handler self event handler error [%s]: %w", t, err)
	}
	sock.Assign(data)
	sock.selfHandled.Add(1)
	sock.lastActivityUnixNs.Store(time.Now().UnixNano())
	e.totalSelfEvents.Add(1)

	return nil
}

// CallParams on params change run the handler.
func (e *Engine) CallParams(ctx context.Context, sock *Socket, msg Event) error {
	params, err := msg.Params()
	if err != nil {
		return fmt.Errorf("received params message and could not extract params: %w", err)
	}

	for _, ph := range e.Handler.getParamsHandlers() {
		data, err := ph(ctx, sock, params)
		if err != nil {
			return fmt.Errorf("handler params handler error: %w", err)
		}
		sock.Assign(data)
	}

	return nil
}

// hasSocket check a socket is there error if it isn't connected or
// doesn't exist.
func (e *Engine) hasSocket(s *Socket) error {
	got, err := e.GetSocket(s.ID())
	if err != nil || got != s {
		return ErrNoSocket
	}
	return nil
}

func isWebSocketUpgrade(r *http.Request) bool {
	for _, val := range r.Header.Values("Upgrade") {
		for tok := range strings.SplitSeq(val, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), "websocket") {
				return true
			}
		}
	}
	return false
}

// ServeHTTP serves this handler.
func (e *Engine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/favicon.ico" {
		if e.IgnoreFaviconRequest {
			w.WriteHeader(404)
			return
		}
	}

	r = takeSocketID(r)

	// Check if we are going to upgrade to a websocket.
	upgrade := isWebSocketUpgrade(r)

	ctx := httpContext(w, r)

	if !upgrade {
		switch r.Method {
		case http.MethodPost:
			e.post(ctx, w, r)
		default:
			e.get(ctx, w, r)
		}
		return
	}

	// Upgrade to the websocket version.
	e.serveWS(ctx, w, r)
}

// post handler.
func (e *Engine) post(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	// Get socket.
	sock, err := NewSocketFromRequest(ctx, e, r)
	if err != nil {
		e.Handler.ErrorHandler(ctx, err)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, e.MaxUploadSize)
	if err := r.ParseMultipartForm(e.MaxUploadSize); err != nil {
		e.Handler.ErrorHandler(ctx, fmt.Errorf("could not parse form for uploads: %w", err))
		return
	}

	var uploadDir string
	ensureUploadDir := func() (string, error) {
		if uploadDir != "" {
			return uploadDir, nil
		}
		var mkErr error
		if e.UploadStagingLocation == "" {
			uploadDir, mkErr = os.MkdirTemp("", "live-upload-*")
		} else {
			if mkErr = os.MkdirAll(e.UploadStagingLocation, 0o700); mkErr == nil {
				uploadDir, mkErr = os.MkdirTemp(e.UploadStagingLocation, "live-upload-*")
			}
		}
		if mkErr != nil {
			return "", fmt.Errorf("%s upload dir creation failed: %w", sock.ID(), mkErr)
		}
		return uploadDir, nil
	}

	for _, config := range sock.UploadConfigs() {
		files := r.MultipartForm.File[config.Name]
		if len(files) == 0 {
			continue
		}
		if config.MaxFiles > 0 && len(files) > config.MaxFiles {
			sock.AssignUpload(config.Name, &Upload{Errors: []error{&UploadError{err: ErrUploadTooManyFiles}}})
			if err := sock.Render(ctx); err != nil {
				e.Handler.ErrorHandler(ctx, err)
				return
			}
			continue
		}
		for _, fileHeader := range files {
			dir, err := ensureUploadDir()
			if err != nil {
				e.Handler.ErrorHandler(ctx, err)
				return
			}
			u := uploadFromFileHeader(fileHeader)
			sock.AssignUpload(config.Name, u)
			handleFileUpload(e, sock, config, u, dir, fileHeader)

			if err := sock.Render(ctx); err != nil {
				e.Handler.ErrorHandler(ctx, err)
				return
			}
		}
	}
}

func uploadFromFileHeader(fh *multipart.FileHeader) *Upload {
	return &Upload{
		Name: fh.Filename,
		Size: fh.Size,
	}
}

func handleFileUpload(h *Engine, sock *Socket, config *UploadConfig, u *Upload, uploadDir string, fileHeader *multipart.FileHeader) {
	appendErr := func(err error) {
		sock.uploadMu.Lock()
		u.Errors = append(u.Errors, err)
		sock.uploadMu.Unlock()
	}

	// Check file claims to be within the max size.
	if config.MaxSize > 0 && fileHeader.Size > config.MaxSize {
		appendErr(&UploadError{additional: fileHeader.Filename, err: ErrUploadTooLarge})
		return
	}

	// Open the incoming file.
	file, err := fileHeader.Open()
	if err != nil {
		appendErr(fmt.Errorf("could not open %s for upload: %w", fileHeader.Filename, err))
		return
	}
	defer file.Close()

	// Check the actual filetype.
	buff := make([]byte, 512)
	n, err := file.Read(buff)
	if err != nil && !errors.Is(err, io.EOF) {
		appendErr(fmt.Errorf("could not check %s for type: %w", fileHeader.Filename, err))
		return
	}
	filetype := http.DetectContentType(buff[:n])
	if len(config.Accept) > 0 && !slices.Contains(config.Accept, filetype) {
		appendErr(&UploadError{additional: fileHeader.Filename, err: ErrUploadNotAccepted})
		return
	}
	sock.uploadMu.Lock()
	u.Type = filetype
	sock.uploadMu.Unlock()

	// Rewind to start of the file.
	_, err = file.Seek(0, io.SeekStart)
	if err != nil {
		appendErr(fmt.Errorf("%s rewind error: %w", fileHeader.Filename, err))
		return
	}

	f, err := os.CreateTemp(uploadDir, "upload-*"+filepath.Ext(fileHeader.Filename))
	if err != nil {
		appendErr(fmt.Errorf("%s upload file creation failed: %w", fileHeader.Filename, err))
		return
	}
	tempPath := f.Name()
	sock.uploadMu.Lock()
	u.internalLocation = tempPath
	u.Name = fileHeader.Filename
	sock.uploadMu.Unlock()

	var reader io.Reader = file
	if config.MaxSize > 0 {
		reader = io.LimitReader(file, config.MaxSize+1)
	}
	written, copyErr := io.Copy(f, io.TeeReader(reader, &UploadProgress{Upload: u, Engine: h, Socket: sock}))
	closeErr := f.Close()
	if copyErr != nil {
		os.Remove(tempPath)
		sock.uploadMu.Lock()
		u.internalLocation = ""
		sock.uploadMu.Unlock()
		appendErr(fmt.Errorf("%s upload failed: %w", fileHeader.Filename, copyErr))
		return
	}
	if config.MaxSize > 0 && written > config.MaxSize {
		os.Remove(tempPath)
		sock.uploadMu.Lock()
		u.internalLocation = ""
		sock.uploadMu.Unlock()
		appendErr(&UploadError{additional: fileHeader.Filename, err: ErrUploadTooLarge})
		return
	}
	if closeErr != nil {
		os.Remove(tempPath)
		sock.uploadMu.Lock()
		u.internalLocation = ""
		sock.uploadMu.Unlock()
		appendErr(fmt.Errorf("%s upload close failed: %w", fileHeader.Filename, closeErr))
		return
	}
	sock.uploadMu.Lock()
	u.Size = written
	sock.uploadMu.Unlock()
}

// get renderer.
func (e *Engine) get(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	getCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Get socket.
	sock := NewSocket(getCtx, e, "")

	// Run mount, this generates the state for the page we are on.
	data, err := e.Handler.MountHandler(getCtx, sock)
	if err != nil {
		e.Handler.ErrorHandler(getCtx, err)
		return
	}
	sock.Assign(data)

	// Handle any query parameters that are on the page.
	for _, ph := range e.Handler.getParamsHandlers() {
		data, err := ph(getCtx, sock, NewParamsFromRequest(r))
		if err != nil {
			e.Handler.ErrorHandler(getCtx, err)
			return
		}
		sock.Assign(data)
	}

	// Render the HTML to display the page.
	render, err := renderSocket(getCtx, e, sock)
	if err != nil {
		e.Handler.ErrorHandler(getCtx, err)
		return
	}
	sock.updateRender(render)

	var page bytes.Buffer
	if err := html.Render(&page, render); err != nil {
		e.Handler.ErrorHandler(getCtx, err)
		return
	}
	sock.saveRender(page.Bytes())

	var rendered bytes.Buffer
	if err := renderPage(&rendered, render, sock.ID()); err != nil {
		e.Handler.ErrorHandler(getCtx, err)
		return
	}

	// Write ID to cookie once mount, params, and render succeed.
	sock.WriteFlashCookie(w)
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	}
	w.WriteHeader(http.StatusOK)
	io.Copy(w, &rendered)
}

// serveWS serve a websocket request to the handler.
func (e *Engine) serveWS(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	opts := e.acceptOptions
	if strings.Contains(r.UserAgent(), "Safari") {
		var local websocket.AcceptOptions
		if opts != nil {
			local = *opts
		}
		local.CompressionMode = websocket.CompressionDisabled
		opts = &local
	}

	c, err := websocket.Accept(w, r, opts)
	if err != nil {
		e.Handler.ErrorHandler(ctx, err)
		return
	}
	defer c.Close(websocket.StatusInternalError, "")
	c.SetReadLimit(e.MaxMessageSize)
	{
		err := e._serveWS(ctx, r, c)
		if err == nil {
			c.Close(websocket.StatusGoingAway, "")
			return
		}
		if errors.Is(err, context.Canceled) {
			return
		}
		switch websocket.CloseStatus(err) {
		case websocket.StatusNormalClosure:
			return
		case websocket.StatusGoingAway:
			return
		case -1:
			return
		default:
			slog.Error("ws closed", "err", fmt.Errorf("ws closed with status (%d): %w", websocket.CloseStatus(err), err))
			return
		}
	}
}

// _serveWS implement the logic for a web socket connection.
func (e *Engine) _serveWS(ctx context.Context, r *http.Request, c *websocket.Conn) error {
	wsCtx, wsCancel := context.WithCancel(ctx)
	defer wsCancel()

	mountErrC := make(chan error, 1)
	mountTask := func(s *Socket, actorCtx context.Context) {
		s.pendingMount.Store(false)
		s.beginMount()
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("socket mount panic", "socket", s.ID(), "panic", rec, "stack", string(debug.Stack()))
				s.discardPendingGo()
				s.setActorCloseStatus(websocket.StatusInternalError)
				mountErrC <- fmt.Errorf("socket mount panic: %v", rec)
				s.cancelActor()
			}
		}()
		assigns, err := e.Handler.MountHandler(actorCtx, s)
		if err != nil {
			s.discardPendingGo()
			mountErrC <- fmt.Errorf("socket mount error: %w", err)
			s.cancelActor()
			return
		}
		s.Assign(assigns)
		s.flushPendingGo()

		for _, ph := range e.Handler.getParamsHandlers() {
			data, err := ph(actorCtx, s, NewParamsFromRequest(r))
			if err != nil {
				mountErrC <- fmt.Errorf("socket params error: %w", err)
				s.cancelActor()
				return
			}
			s.Assign(data)
		}

		if err := s.renderDirect(actorCtx); err != nil {
			mountErrC <- fmt.Errorf("socket render error: %w", err)
			s.cancelActor()
			return
		}
		mountErrC <- nil
	}

	// Register a socket for this connection with the server.
	sock, page := e.connectSocket(wsCtx, r, c, mountTask)
	defer e.DeleteSocket(sock)

	// Tell the client which socket it has, and which page its updates start
	// from. An older client has no use for the page.
	data := connectData{ID: sock.ID()}
	if sock.canSync {
		data.Page = string(page)
	}
	connected, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("could not encode connect event: %w", err)
	}
	if err := writeTimeout(ctx, time.Second*5, c, Event{T: EventConnect, Data: connected}); err != nil {
		return fmt.Errorf("writing to socket error: %w", err)
	}

	// Start the actor after EventConnect succeeds so queued mount runs first.
	sock.startActor(wsCtx)

	// Internal errors buffered so reader and processor can exit without blocking.
	internalErrors := make(chan error, 2)

	// Signaled once the websocket reader exits so already-received events drain
	// before cancelling the socket actor.
	readClosed := make(chan error, 1)

	// Closed once the client event processor finishes draining incoming.
	procDone := make(chan struct{})

	// Event errors.
	eventErrors := make(chan ErrorEvent)

	// Closed once the handler has mounted. Events that arrive earlier wait.
	mounted := make(chan struct{})

	// Decouple websocket reading from actor execution so client disconnects are
	// observed even if a handler blocks on the actor.
	incoming := make(chan []byte, maxMessageBufferSize)
	var closeIncomingOnce sync.Once
	closeIncoming := func() {
		closeIncomingOnce.Do(func() { close(incoming) })
	}

	// Separate context for c.Read so parent ctx cancellation lets us send a
	// StatusGoingAway close frame instead of coder/websocket aborting the TCP
	// connection with EOF before Close runs.
	readCtx, readCancel := context.WithCancel(context.Background())
	defer readCancel()

	sendInternalErr := func(err error) bool {
		select {
		case internalErrors <- err:
			return true
		case <-wsCtx.Done():
			return false
		}
	}
	sendEventErr := func(ee ErrorEvent) bool {
		select {
		case eventErrors <- ee:
			return true
		case <-wsCtx.Done():
			return false
		}
	}

	// Read frames from the websocket connection without blocking on actor work.
	go func() {
		defer closeIncoming()
		for {
			t, d, err := c.Read(readCtx)
			if err != nil {
				closeIncoming()
				readClosed <- err
				return
			}
			switch t {
			case websocket.MessageText:
				select {
				case incoming <- d:
				case <-wsCtx.Done():
					return
				}
			case websocket.MessageBinary:
				slog.Warn("binary messages unhandled")
			}
		}
	}()

	// Dispatch incoming client events sequentially to the socket's actor.
	go func() {
		defer close(procDone)
		select {
		case <-mounted:
		case <-wsCtx.Done():
			return
		}
		for {
			var d []byte
			var ok bool
			select {
			case d, ok = <-incoming:
				if !ok {
					return
				}
			case <-wsCtx.Done():
				return
			}
			var m Event
			if err := json.Unmarshal(d, &m); err != nil {
				sendInternalErr(err)
				return
			}
			var evErr, renderErr error
			doErr := sock.do(wsCtx, func(actorCtx context.Context) {
				switch m.T {
				case EventParams:
					evErr = e.CallParams(actorCtx, sock, m)
				default:
					evErr = e.CallEvent(actorCtx, m.T, sock, m)
				}
				renderErr = sock.renderDirect(actorCtx)
			})
			if doErr != nil {
				if !errors.Is(doErr, context.Canceled) {
					sendInternalErr(fmt.Errorf("socket handle error: %w", doErr))
				}
				return
			}
			if evErr != nil {
				switch {
				case errors.Is(evErr, ErrNoEventHandler):
					if m.T == EventParams {
						slog.Error("event params error", "event", m, "err", evErr)
					} else {
						slog.Error("event default error", "event", m, "err", evErr)
					}
				default:
					if !sendEventErr(ErrorEvent{Source: m, Err: evErr.Error()}) {
						return
					}
				}
			}
			if renderErr != nil {
				sendInternalErr(fmt.Errorf("socket handle error: %w", renderErr))
				return
			}
			if err := sock.Send(EventAck, nil, WithID(m.ID)); err != nil {
				sendInternalErr(fmt.Errorf("socket send error: %w", err))
				return
			}
		}
	}()

	// Wait for the initial mount, params, and render on the socket's actor.
	select {
	case err := <-mountErrC:
		if err != nil {
			c.Close(websocket.StatusInternalError, "")
			return err
		}
	case <-sock.done:
		select {
		case err := <-mountErrC:
			if err != nil {
				c.Close(websocket.StatusInternalError, "")
				return err
			}
		default:
		}
		c.Close(sock.closeStatus(), "")
		return nil
	case <-wsCtx.Done():
		c.Close(websocket.StatusGoingAway, "")
		return nil
	}
	close(mounted)

	drainOnDisconnect := func(retErr error) error {
		if ctx.Err() != nil {
			c.Close(websocket.StatusGoingAway, "")
			return nil
		}
		timer := time.NewTimer(disconnectDrainTimeout)
		defer timer.Stop()
		for {
			select {
			case <-procDone:
				if ctx.Err() != nil {
					c.Close(websocket.StatusGoingAway, "")
					return nil
				}
				return retErr
			default:
			}
			select {
			case <-procDone:
				if ctx.Err() != nil {
					c.Close(websocket.StatusGoingAway, "")
					return nil
				}
				return retErr
			case <-sock.msgs:
				sock.backlog.refill(sock.msgs)
			case <-eventErrors:
			case err := <-internalErrors:
				if err != nil {
					if errors.Is(err, ErrNoSocket) {
						c.Close(sock.closeStatus(), "")
						return nil
					}
					return err
				}
			case <-sock.done:
				if ctx.Err() != nil {
					c.Close(websocket.StatusGoingAway, "")
					return nil
				}
				if code := sock.closeStatus(); code != websocket.StatusGoingAway {
					c.Close(code, "")
					return nil
				}
				return retErr
			case <-ctx.Done():
				c.Close(websocket.StatusGoingAway, "")
				return nil
			case <-timer.C:
				return retErr
			}
		}
	}

	// Send events to the websocket connection.
	for {
		select {
		case msg := <-sock.msgs:
			sock.backlog.refill(sock.msgs)
			if err := writeTimeout(ctx, time.Second*5, c, msg); err != nil {
				return drainOnDisconnect(fmt.Errorf("writing to socket error: %w", err))
			}
		case ee := <-eventErrors:
			d, err := json.Marshal(ee)
			if err != nil {
				return fmt.Errorf("writing to socket error: %w", err)
			}
			if err := writeTimeout(ctx, time.Second*5, c, Event{T: EventError, Data: d}); err != nil {
				return drainOnDisconnect(fmt.Errorf("writing to socket error: %w", err))
			}
		case readErr := <-readClosed:
			return drainOnDisconnect(readErr)
		case err := <-internalErrors:
			if err != nil {
				if errors.Is(err, ErrNoSocket) {
					c.Close(sock.closeStatus(), "")
					return nil
				}
				if websocket.CloseStatus(err) != -1 || errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) {
					return err
				}
				d, merr := json.Marshal(err.Error())
				if merr != nil {
					return fmt.Errorf("writing to socket error: %w", merr)
				}
				if werr := writeTimeout(ctx, time.Second*5, c, Event{T: EventError, Data: d}); werr != nil {
					return drainOnDisconnect(fmt.Errorf("writing to socket error: %w", werr))
				}
				// Something catastrophic has happened.
				c.Close(websocket.StatusInternalError, "")
				return fmt.Errorf("internal error: %w", err)
			}
		case <-sock.done:
			c.Close(sock.closeStatus(), "")
			return nil
		case <-ctx.Done():
			c.Close(websocket.StatusGoingAway, "")
			return nil
		}
	}
}

// DisconnectSocket drops sock like DeleteSocket, using close code 1012
// (StatusServiceRestart) so connected clients transition to disconnected and
// automatically reconnect. The socket's stored state is removed, so the client
// mounts again with fresh state. DeleteSocket closes with 1001 (StatusGoingAway),
// after which clients stay disconnected.
func (e *Engine) DisconnectSocket(sock *Socket) {
	if e == nil || sock == nil {
		return
	}
	sock.setActorCloseStatus(websocket.StatusServiceRestart)
	e.DeleteSocket(sock)
}
