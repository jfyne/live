package main

import (
	"context"
	_ "embed"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"unicode/utf8"

	"github.com/jfyne/live"
	"github.com/jfyne/live/examples"
)

const (
	validate = "validate"
	save     = "save"
	done     = "done"
)

//go:embed view.html
var viewHTML string

type form struct {
	Errors map[string]string
}

type task struct {
	ID       string
	Name     string
	Complete bool
}

type model struct {
	Tasks []task
	Form  form
}

func modelFromSocket(s *live.Socket) model {
	m, ok := s.Assigns().(model)
	if !ok {
		return model{Form: form{Errors: map[string]string{}}}
	}
	return model{
		Tasks: slices.Clone(m.Tasks),
		Form:  form{Errors: map[string]string{}},
	}
}

func validateMessage(msg string) string {
	n := utf8.RuneCountInString(msg)
	if n < 10 {
		return fmt.Sprintf("Length of 10 required, have %d", n)
	}
	if n > 20 {
		return fmt.Sprintf("Your task name is too long > 20, have %d", n)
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
		if vm := validateMessage(p.String("task")); vm != "" {
			m.Form.Errors["message"] = vm
		}
		return m, nil
	})

	// Handle form saving.
	h.HandleEvent(save, func(ctx context.Context, s *live.Socket, p live.Params) (any, error) {
		m := modelFromSocket(s)
		ts := p.String("task")
		if vm := validateMessage(ts); vm != "" {
			m.Form.Errors["message"] = vm
			return m, nil
		}
		m.Tasks = append(m.Tasks, task{
			ID:       live.NewID(),
			Name:     ts,
			Complete: p.Checkbox("complete"),
		})
		return m, nil
	})

	// Handle completing tasks.
	h.HandleEvent(done, func(ctx context.Context, s *live.Socket, p live.Params) (any, error) {
		m := modelFromSocket(s)
		id := p.String("id")
		for idx, item := range m.Tasks {
			if item.ID == id {
				m.Tasks[idx].Complete = !item.Complete
				break
			}
		}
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
