package live

import (
	"context"
	"net/http"
)

type contextKey string

const (
	requestKey contextKey = "context_request"
	writerKey  contextKey = "context_writer"
	// socketIDKey holds the socket ID a page sent in its URL.
	socketIDKey contextKey = "context_socket_id"
	// actorSocketKey marks execution running on the socket's actor goroutine.
	actorSocketKey contextKey = "context_actor_socket"
)

func contextWithActorSocket(ctx context.Context, s *Socket) context.Context {
	return context.WithValue(ctx, actorSocketKey, s)
}

func actorSocket(ctx context.Context) *Socket {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(actorSocketKey).(*Socket)
	return s
}

// WithoutActorContext returns ctx with any socket actor marker removed so
// background goroutines derived from a handler context are treated as external
// callers by Socket.Self and Socket.Render.
func WithoutActorContext(ctx context.Context) context.Context {
	if ctx == nil || actorSocket(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, actorSocketKey, nil)
}

// contextWithRequest embed the initiating request within the context.
func contextWithRequest(ctx context.Context, r *http.Request) context.Context {
	return context.WithValue(ctx, requestKey, r)
}

// Request pulls out an initiating request from a context.
func Request(ctx context.Context) *http.Request {
	data := ctx.Value(requestKey)
	r, ok := data.(*http.Request)
	if !ok {
		return nil
	}
	return r
}

// contextWithWriter embed the response writer within the context.
func contextWithWriter(ctx context.Context, w http.ResponseWriter) context.Context {
	return context.WithValue(ctx, writerKey, w)
}

// Writer pulls out a response writer from a context.
func Writer(ctx context.Context) http.ResponseWriter {
	data := ctx.Value(writerKey)
	w, ok := data.(http.ResponseWriter)
	if !ok {
		return nil
	}
	return w
}
