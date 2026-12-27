package main

import (
	"context"
	_ "embed"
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

func (c clock) FormattedTime() string {
	return c.Time.Format("15:04:05")
}

func newHandler(tickInterval time.Duration) (*live.Handler, error) {
	t, err := examples.ParseTemplates(viewHTML)
	if err != nil {
		return nil, err
	}

	v, err := live.NewView[clock](
		live.WithViewTemplate[clock](t),
		live.WithViewMount(func(_ context.Context, s *live.SocketOf[clock]) error {
			if !s.HasState() {
				s.Set(clock{Time: time.Now()})
			}

			// s.Go skips HTTP GET renders, waits until mount commits state,
			// and cancels when the WebSocket disconnects.
			s.Go(func(ctx context.Context) {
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
			})
			return nil
		}),
	)
	if err != nil {
		return nil, err
	}

	// HandleSelfPayload decodes and validates the tick event payload as time.Time.
	live.HandleSelfPayload(v, tick, func(_ context.Context, s *live.SocketOf[clock], now time.Time) error {
		s.Set(clock{Time: now})
		return nil
	})

	return v.Handler(), nil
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
