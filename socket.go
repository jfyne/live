package live

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/rs/xid"
	"golang.org/x/net/html"
)

const (
	// maxMessageBufferSize the maximum number of messages per socket in a buffer.
	// More than that wait in the backlog of the socket.
	maxMessageBufferSize = 16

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

type SocketID string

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

	selfChan chan socketSelfOp
	done     chan struct{}

	// stateMu guards the state of this socket in the store.
	stateMu      sync.Mutex
	stateDeleted bool

	// backlog holds messages that don't fit in msgs.
	backlog backlog
}

// Render executes the template, computes a diff against the previous render,
// sends any patches to the client, and updates the stored render tree.
// It is safe for concurrent use.
func (s *Socket) Render(ctx context.Context) error {
	s.renderMu.Lock()
	defer s.renderMu.Unlock()
	render, err := renderSocket(ctx, s.engine, s)
	if err != nil {
		return err
	}
	s.updateRender(render)
	return nil
}

type socketSelfOp struct {
	Event Event
	resp  chan bool
	err   chan error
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
	s := &Socket{
		id:            withID,
		engine:        e,
		connected:     withID != "",
		closeSlow:     func() {},
		uploadConfigs: []*UploadConfig{},
		msgs:          make(chan Event, maxMessageBufferSize),
		selfChan:      make(chan socketSelfOp),
		done:          make(chan struct{}),
	}
	if withID == "" {
		s.id = SocketID(NewID())
	}
	return s
}

// NewSocket creates a new default socket.
func NewSocket(ctx context.Context, e *Engine, withID SocketID) *Socket {
	s := newSocket(e, withID)
	go s.operate(ctx)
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

// Self sends an event to this socket itself. Will be handled in the
// handlers HandleSelf function.
func (s *Socket) Self(ctx context.Context, event string, data any) error {
	op := socketSelfOp{
		Event: Event{T: event, SelfData: data},
		resp:  make(chan bool, 1),
		err:   make(chan error, 1),
	}
	select {
	case s.selfChan <- op:
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return ErrNoSocket
	}
	select {
	case <-op.resp:
		return nil
	case err := <-op.err:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return ErrNoSocket
	}
}

func (s *Socket) operate(ctx context.Context) {
	if s.done != nil {
		defer close(s.done)
	}
	for {
		select {
		case op := <-s.selfChan:
			s.engine.self(ctx, s, op.Event)
			op.resp <- true
		case <-ctx.Done():
			return
		}
	}
}

// Broadcast sends an event to all sockets on this same engine.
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
	if _, overflowed := s.backlog.send(s.msgs, msg); overflowed {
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
