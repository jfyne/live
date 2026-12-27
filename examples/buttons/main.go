package main

import (
	"context"
	_ "embed"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/jfyne/live"
	"github.com/jfyne/live/examples"
)

const (
	inc = "inc"
	dec = "dec"
)

//go:embed view.html
var viewHTML string

type counter struct {
	Value int
}

func newHandler() (*live.Handler, error) {
	t, err := examples.ParseTemplates(viewHTML)
	if err != nil {
		return nil, err
	}

	v, err := live.NewView[counter](live.WithViewTemplate[counter](t))
	if err != nil {
		return nil, err
	}

	// Increment event: each click increases the count by one.
	v.HandleEvent(inc, func(_ context.Context, s *live.SocketOf[counter], _ live.Params) error {
		s.Update(func(c *counter) { c.Value++ })
		return nil
	})

	// Decrement event: each click decreases the count by one.
	v.HandleEvent(dec, func(_ context.Context, s *live.SocketOf[counter], _ live.Params) error {
		s.Update(func(c *counter) { c.Value-- })
		return nil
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
