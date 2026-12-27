package main

import (
	"context"
	_ "embed"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/jfyne/live"
	"github.com/jfyne/live/examples"
)

const regenerate = "regenerate"

//go:embed view.html
var viewHTML string

type RandomEngine struct {
	*live.Engine
}

func NewRandomEngine(ctx context.Context, h *live.Handler) *RandomEngine {
	return &RandomEngine{
		live.NewHttpHandler(ctx, h),
	}
}

func (e *RandomEngine) Start(ctx context.Context, interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := e.Broadcast(regenerate, rand.Perm(9)); err != nil {
					slog.Error("broadcast chart update failed", "err", err)
				}
			}
		}
	}()
}

type chartData struct {
	Sales []int
}

func newHandler() (*live.Handler, error) {
	t, err := examples.ParseTemplates(viewHTML)
	if err != nil {
		return nil, err
	}

	v, err := live.NewView[chartData](
		live.WithViewTemplate[chartData](t),
		live.WithViewMount(func(_ context.Context, s *live.SocketOf[chartData]) error {
			if !s.HasState() {
				s.Set(chartData{Sales: rand.Perm(9)})
			}
			return nil
		}),
	)
	if err != nil {
		return nil, err
	}

	// Server side events.
	// Regenerate event updates the chart with new sales data.
	live.HandleSelfPayload(v, regenerate, func(_ context.Context, s *live.SocketOf[chartData], sales []int) error {
		s.Set(chartData{Sales: slices.Clone(sales)})
		return nil
	})

	return v.Handler(), nil
}

func newMux(ctx context.Context, interval time.Duration) (http.Handler, *RandomEngine, error) {
	h, err := newHandler()
	if err != nil {
		return nil, nil, err
	}
	e := NewRandomEngine(ctx, h)
	e.Start(ctx, interval)

	mux := http.NewServeMux()
	mux.Handle("/", e)
	mux.Handle("/live.js", live.Javascript{})
	mux.Handle("/auto.js.map", live.JavascriptMap{})
	return mux, e, nil
}

func run(ctx context.Context) error {
	mux, _, err := newMux(ctx, 2*time.Second)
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
