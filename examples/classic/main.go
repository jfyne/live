package main

import (
	"context"
	_ "embed"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/jfyne/live"
	"github.com/jfyne/live/examples"
)

const (
	inc  = "inc"
	dec  = "dec"
	ping = "ping"
	pong = "pong"
)

//go:embed view.html
var viewHTML string

type classicState struct {
	Value int
	Step  int
	Note  string
}

func stateFromSocket(s *live.Socket) classicState {
	st, ok := s.Assigns().(classicState)
	if !ok {
		return classicState{Step: 1}
	}
	return st
}

func newHandler(onUnmount func(*live.Socket)) (*live.Handler, error) {
	t, err := examples.ParseTemplates(viewHTML)
	if err != nil {
		return nil, err
	}

	// Classic untyped live.NewHandler API kept for backwards compatibility.
	h := live.NewHandler(live.WithTemplateRenderer(t))

	h.MountHandler = func(_ context.Context, s *live.Socket) (any, error) {
		return stateFromSocket(s), nil
	}

	h.UnmountHandler = func(s *live.Socket) error {
		if onUnmount != nil {
			onUnmount(s)
		}
		return nil
	}

	h.HandleParams(func(_ context.Context, s *live.Socket, p live.Params) (any, error) {
		st := stateFromSocket(s)
		if step := p.Int("step"); step > 0 {
			st.Step = step
		}
		return st, nil
	})

	h.HandleEvent(inc, func(_ context.Context, s *live.Socket, _ live.Params) (any, error) {
		st := stateFromSocket(s)
		st.Value += st.Step
		return st, nil
	})

	h.HandleEvent(dec, func(_ context.Context, s *live.Socket, _ live.Params) (any, error) {
		st := stateFromSocket(s)
		st.Value -= st.Step
		return st, nil
	})

	h.HandleEvent(ping, func(ctx context.Context, s *live.Socket, _ live.Params) (any, error) {
		st := stateFromSocket(s)
		if err := s.Self(ctx, pong, "hello from self"); err != nil {
			return st, err
		}
		return st, nil
	})

	h.HandleSelf(pong, func(_ context.Context, s *live.Socket, data any) (any, error) {
		msg, ok := data.(string)
		if !ok {
			return s.Assigns(), fmt.Errorf("expected string for pong, got %T", data)
		}
		st := stateFromSocket(s)
		st.Note = msg
		return st, nil
	})

	return h, nil
}

func newMux(ctx context.Context, onUnmount func(*live.Socket)) (http.Handler, error) {
	h, err := newHandler(onUnmount)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("/", live.NewHttpHandler(ctx, h))
	mux.Handle("/live.js", live.Javascript{})
	mux.Handle("/auto.js.map", live.JavascriptMap{})
	return mux, nil
}

func run(ctx context.Context) error {
	mux, err := newMux(ctx, nil)
	if err != nil {
		return err
	}
	return examples.Serve(ctx, ":8080", mux)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("server error", "err", err)
		os.Exit(1)
	}
}
