package live

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
)

//var _ Handler = &BaseHandler{}

// HandlerConfig applies config to a handler.
type HandlerConfig func(h *Handler) error

// MountHandler the func that is called by a handler to gather data to
// be rendered in a template. This is called on first GET and then later when
// the web socket first connects. It should return the state to be maintained
// in the socket.
type MountHandler func(ctx context.Context, c *Socket) (any, error)

// UnmountHandler the func that is called by a handler to report that a connection
// is closed. This is called on websocket close. Can be used to track number of
// connected users. Teardown waits for any currently running actor task to
// finish, so handlers should respect ctx.Done() for prompt disconnect/shutdown.
type UnmountHandler func(c *Socket) error

// RenderHandler the func that is called to render the current state of the
// data for the socket.
type RenderHandler func(ctx context.Context, rc *RenderContext) (io.Reader, error)

// ErrorHandler if an error occurs during the mount and render cycle
// a handler of this type will be called.
type ErrorHandler func(ctx context.Context, err error)

// EventHandler a function to handle events, returns the data that should
// be set to the socket after handling. Because the returned value replaces any
// concurrent Socket.Update calls, background goroutines should mutate state via
// Socket.Self (or use View[S]).
type EventHandler func(context.Context, *Socket, Params) (any, error)

// SelfHandler a function to handle self events, returns the data that should
// be set to the socket after handling. Because the returned value replaces any
// concurrent Socket.Update calls, background goroutines should mutate state via
// Socket.Self (or use View[S]). Broadcast handlers run concurrently across
// sockets and share the same payload, so payloads must be treated as read-only.
type SelfHandler func(context.Context, *Socket, any) (any, error)

// FallbackEventHandler handles client events when no exact HandleEvent handler matches.
type FallbackEventHandler func(ctx context.Context, s *Socket, event string, p Params) (any, error)

// FallbackSelfHandler handles self events when no exact HandleSelf handler matches.
type FallbackSelfHandler func(ctx context.Context, s *Socket, event string, data any) (any, error)

// Handler.
type Handler struct {
	// MountHandler a user should provide the mount function. This is what
	// is called on initial GET request and later when the websocket connects.
	// Data to render the handler should be fetched here and returned.
	MountHandler MountHandler
	// UnmountHandler used to track websocket disconnections.
	UnmountHandler UnmountHandler
	// Render is called to generate the HTML of a Socket. It is defined
	// by default and will render any template provided.
	RenderHandler RenderHandler
	// Error is called when an error occurs during the mount and render
	// stages of the handler lifecycle.
	ErrorHandler ErrorHandler
	mu           sync.RWMutex
	// eventHandlers the map of client event handlers.
	eventHandlers map[string]EventHandler
	// selfHandlers the map of handler event handlers.
	selfHandlers map[string]SelfHandler
	// paramsHandlers a slice of handlers which respond to a change in URL parameters.
	paramsHandlers []EventHandler
	// fallbackEvent runs when no exact event handler matches.
	fallbackEvent FallbackEventHandler
	// fallbackSelf runs when no exact self handler matches.
	fallbackSelf FallbackSelfHandler
	// unmountHandlers additive unmount hooks that run after UnmountHandler.
	unmountHandlers []UnmountHandler
}

// NewHandler sets up a base handler for live.
func NewHandler(configs ...HandlerConfig) *Handler {
	h := &Handler{
		eventHandlers:  make(map[string]EventHandler),
		selfHandlers:   make(map[string]SelfHandler),
		paramsHandlers: []EventHandler{},
		MountHandler: func(ctx context.Context, s *Socket) (any, error) {
			return nil, nil
		},
		UnmountHandler: func(s *Socket) error {
			return nil
		},
		RenderHandler: func(ctx context.Context, rc *RenderContext) (io.Reader, error) {
			return nil, ErrNoRenderer
		},
		ErrorHandler: func(ctx context.Context, err error) {
			w := Writer(ctx)
			if w != nil {
				w.WriteHeader(500)
				w.Write([]byte(err.Error()))
			}
		},
	}
	for _, conf := range configs {
		if err := conf(h); err != nil {
			slog.Warn("apply config", "err", err)
		}
	}
	return h
}

// HandleEvent handles an event that comes from the client. For example a click
// from `live-click="myevent"`. Because EventHandler returns the full state to
// assign back onto the socket, background goroutines should send updates via
// Socket.Self rather than Socket.Update (or use View[S]).
func (h *Handler) HandleEvent(t string, handler EventHandler) {
	h.mu.Lock()
	h.eventHandlers[t] = handler
	h.mu.Unlock()
}

// HandleSelf handles an event that comes from the server side socket. For example calling
// h.Self(socket, msg) will be handled here. Broadcast payloads are shared
// concurrently across sockets and must be treated as read-only.
func (h *Handler) HandleSelf(t string, handler SelfHandler) {
	h.mu.Lock()
	h.selfHandlers[t] = handler
	h.mu.Unlock()
}

// HandleParams handles a URL query parameter change. This is useful for handling
// things like pagination, or some filtering.
func (h *Handler) HandleParams(handler EventHandler) {
	h.mu.Lock()
	h.paramsHandlers = append(h.paramsHandlers, handler)
	h.mu.Unlock()
}

// HandleFallbackEvent sets a fallback handler invoked when no exact HandleEvent
// handler is registered for an incoming client event.
func (h *Handler) HandleFallbackEvent(handler FallbackEventHandler) {
	h.mu.Lock()
	h.fallbackEvent = handler
	h.mu.Unlock()
}

// HandleFallbackSelf sets a fallback handler invoked when no exact HandleSelf
// handler is registered for an incoming self or broadcast event.
func (h *Handler) HandleFallbackSelf(handler FallbackSelfHandler) {
	h.mu.Lock()
	h.fallbackSelf = handler
	h.mu.Unlock()
}

// HandleUnmount registers an additive unmount hook called when a socket
// disconnects. Unlike setting UnmountHandler directly, multiple hooks coexist
// and are not overwritten if UnmountHandler is assigned later.
func (h *Handler) HandleUnmount(handler UnmountHandler) {
	if handler == nil {
		return
	}
	h.mu.Lock()
	h.unmountHandlers = append(h.unmountHandlers, handler)
	h.mu.Unlock()
}

func (h *Handler) getParamsHandlers() []EventHandler {
	h.mu.RLock()
	out := slices.Clone(h.paramsHandlers)
	h.mu.RUnlock()
	return out
}

func (h *Handler) getFallbackEvent() FallbackEventHandler {
	h.mu.RLock()
	fb := h.fallbackEvent
	h.mu.RUnlock()
	return fb
}

func (h *Handler) getFallbackSelf() FallbackSelfHandler {
	h.mu.RLock()
	fb := h.fallbackSelf
	h.mu.RUnlock()
	return fb
}

func (h *Handler) getUnmountHandlers() []UnmountHandler {
	h.mu.RLock()
	out := slices.Clone(h.unmountHandlers)
	h.mu.RUnlock()
	return out
}

func (h *Handler) runUnmount(s *Socket) {
	if h.UnmountHandler != nil {
		if err := h.UnmountHandler(s); err != nil {
			slog.Error("socket unmount error", "err", err)
		}
	}
	for _, fn := range h.getUnmountHandlers() {
		if err := fn(s); err != nil {
			slog.Error("socket unmount error", "err", err)
		}
	}
}

func (h *Handler) getEvent(t string) (EventHandler, error) {
	h.mu.RLock()
	handler, ok := h.eventHandlers[t]
	h.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("no event handler for %s: %w", t, ErrNoEventHandler)
	}
	return handler, nil
}
func (h *Handler) getSelf(t string) (SelfHandler, error) {
	h.mu.RLock()
	handler, ok := h.selfHandlers[t]
	h.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("no self handler for %s: %w", t, ErrNoEventHandler)
	}
	return handler, nil
}
