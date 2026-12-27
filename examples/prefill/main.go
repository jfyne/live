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
	"unicode/utf8"

	"github.com/jfyne/live"
	"github.com/jfyne/live/examples"
)

const (
	validate = "validate"
	save     = "save"
)

//go:embed view.html
var viewHTML string

type model struct {
	Validation string
	Name       string
	Age        int
}

func validateName(name string) string {
	n := utf8.RuneCountInString(name)
	if n <= 5 {
		return fmt.Sprintf("short name (%d)", n)
	}
	if n > 10 {
		return fmt.Sprintf("long name (%d)", n)
	}
	return ""
}

func newHandler() (*live.Handler, error) {
	t, err := examples.ParseTemplates(viewHTML)
	if err != nil {
		return nil, err
	}

	v, err := live.NewView[model](
		live.WithViewTemplate[model](t),
		live.WithViewMount(func(_ context.Context, s *live.SocketOf[model]) error {
			if !s.HasState() {
				s.Set(model{
					Name: "Test User",
					Age:  35,
				})
			}
			return nil
		}),
	)
	if err != nil {
		return nil, err
	}

	// Validate the form.
	v.HandleEvent(validate, func(_ context.Context, s *live.SocketOf[model], p live.Params) error {
		msg := validateName(p.String("name"))
		s.Update(func(m *model) {
			m.Validation = msg
		})
		return nil
	})

	// Handle form saving.
	v.HandleEvent(save, func(_ context.Context, s *live.SocketOf[model], p live.Params) error {
		name := p.String("name")
		msg := validateName(name)
		age := p.Int("age")
		s.Update(func(m *model) {
			m.Validation = msg
			if msg != "" {
				return
			}
			m.Name = name
			m.Age = age
		})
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
