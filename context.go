package live

import (
	"context"
	"encoding/json"
	"net/http"
)

type contextKey string

const (
	requestKey contextKey = "context_request"
	writerKey  contextKey = "context_writer"
	// socketIDKey holds the socket ID a page sent in its URL.
	socketIDKey contextKey = "context_socket_id"
	// rawSelfDataKey carries the raw JSON bytes of Event.SelfData during a
	// HandleSelf call so typed payload decoders preserve exact precision while
	// classic handlers keep standard float64 JSON decoding.
	rawSelfDataKey contextKey = "context_raw_self_data"
)

func contextWithRawSelfData(ctx context.Context, raw json.RawMessage) context.Context {
	if len(raw) == 0 {
		return context.WithValue(ctx, rawSelfDataKey, nil)
	}
	return context.WithValue(ctx, rawSelfDataKey, raw)
}

func rawSelfDataFromContext(ctx context.Context) (json.RawMessage, bool) {
	if ctx == nil {
		return nil, false
	}
	raw, ok := ctx.Value(rawSelfDataKey).(json.RawMessage)
	if !ok || len(raw) == 0 {
		return nil, false
	}
	return raw, true
}

// WithoutRawSelfData returns ctx with any raw SelfData JSON bytes removed so
// synchronous intra-actor dispatches do not inherit an outer event's payload.
func WithoutRawSelfData(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	if _, ok := rawSelfDataFromContext(ctx); !ok {
		return ctx
	}
	return context.WithValue(ctx, rawSelfDataKey, nil)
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
