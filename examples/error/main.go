package main

import (
	"context"
	_ "embed"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/jfyne/live"
	"github.com/jfyne/live/examples"
)

const problem = "problem"

//go:embed view.html
var viewHTML string

func newHandler() (*live.Handler, error) {
	t, err := examples.ParseTemplates(viewHTML)
	if err != nil {
		return nil, err
	}

	v, err := live.NewView[struct{}](
		live.WithViewTemplate[struct{}](t),
		// Uncomment the option below to see the server respond with an error immediately.
		//
		// live.WithViewMount(func(_ context.Context, _ *live.SocketOf[struct{}]) error {
		// 	return errors.New("mount failure")
		// }),
		live.WithViewError[struct{}](func(ctx context.Context, err error) {
			w := live.Writer(ctx)
			if w == nil {
				slog.Error("handler error without response writer", "err", err)
				return
			}
			http.Error(w, "this is a bad request: "+err.Error(), http.StatusBadRequest)
		}),
	)
	if err != nil {
		return nil, err
	}

	v.HandleEvent(problem, func(_ context.Context, _ *live.SocketOf[struct{}], p live.Params) error {
		msg := p.String("msg")
		if msg == "" {
			msg = "hello"
		}
		return errors.New(msg)
	})

	return v.Handler(), nil
}

func newMux(ctx context.Context) (http.Handler, error) {
	h, err := newHandler()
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
	mux, err := newMux(ctx)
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
