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
	"time"

	"github.com/jfyne/live"
	"github.com/jfyne/live/examples"
)

const tick = "tick"

//go:embed view.html
var viewHTML string

type clock struct {
	Time time.Time
}

func clockFromSocket(s *live.Socket) clock {
	c, ok := s.Assigns().(clock)
	if !ok {
		return clock{Time: time.Now()}
	}
	return c
}

func (c clock) FormattedTime() string {
	return c.Time.Format("15:04:05")
}

func newHandler(tickInterval time.Duration) (*live.Handler, error) {
	t, err := examples.ParseTemplates(viewHTML)
	if err != nil {
		return nil, err
	}

	h := live.NewHandler(live.WithTemplateRenderer(t))

	h.MountHandler = func(ctx context.Context, s *live.Socket) (any, error) {
		// Transform the socket data into our view model if available.
		c := clockFromSocket(s)

		// When mounting the websocket connection, start a single ticker that
		// stops when the connection context is canceled.
		if s.Connected() {
			go func() {
				ticker := time.NewTicker(tickInterval)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case now := <-ticker.C:
						if err := s.Self(ctx, tick, now); err != nil {
							return
						}
					}
				}
			}()
		}
		return c, nil
	}

	// tick event updates the clock on each tick.
	h.HandleSelf(tick, func(ctx context.Context, s *live.Socket, d any) (any, error) {
		now, ok := d.(time.Time)
		if !ok {
			return s.Assigns(), fmt.Errorf("expected time.Time for tick, got %T", d)
		}
		return clock{Time: now}, nil
	})

	return h, nil
}

func newMux(ctx context.Context, tickInterval time.Duration) (http.Handler, error) {
	h, err := newHandler(tickInterval)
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
	mux, err := newMux(ctx, time.Second)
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
