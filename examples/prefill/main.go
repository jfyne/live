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

func modelFromSocket(s *live.Socket) model {
	m, ok := s.Assigns().(model)
	if !ok {
		return model{
			Name: "Test User",
			Age:  35,
		}
	}
	m.Validation = ""
	return m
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

	h := live.NewHandler(live.WithTemplateRenderer(t))

	h.MountHandler = func(ctx context.Context, s *live.Socket) (any, error) {
		return modelFromSocket(s), nil
	}

	// Validate the form.
	h.HandleEvent(validate, func(ctx context.Context, s *live.Socket, p live.Params) (any, error) {
		m := modelFromSocket(s)
		m.Validation = validateName(p.String("name"))
		return m, nil
	})

	// Handle form saving.
	h.HandleEvent(save, func(ctx context.Context, s *live.Socket, p live.Params) (any, error) {
		m := modelFromSocket(s)
		name := p.String("name")
		if msg := validateName(name); msg != "" {
			m.Validation = msg
			return m, nil
		}
		m.Name = name
		m.Age = p.Int("age")
		return m, nil
	})

	return h, nil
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
