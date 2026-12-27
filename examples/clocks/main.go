package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/jfyne/live"
	"github.com/jfyne/live/examples"
	"github.com/jfyne/live/examples/components"
	"github.com/jfyne/live/page"
)

func newMux(ctx context.Context) http.Handler {
	h := live.NewHandler(
		page.WithComponentMount(func(ctx context.Context, h *live.Handler, s *live.Socket) (*page.Component, error) {
			return components.NewPage("app", h, s, "Clocks")
		}),
		page.WithComponentRenderer(),
	)

	mux := http.NewServeMux()
	mux.Handle("/", live.NewHttpHandler(ctx, h))
	mux.Handle("/live.js", live.Javascript{})
	mux.Handle("/auto.js.map", live.JavascriptMap{})
	return mux
}

func run(ctx context.Context) error {
	return examples.Serve(ctx, ":8080", newMux(ctx))
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("server error", "err", err)
		os.Exit(1)
	}
}
