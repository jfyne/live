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

	v, err := live.NewView[model](
		live.WithViewTemplate[model](t),
		live.WithViewMount(func(_ context.Context, s *live.SocketOf[model]) error {
			if !s.HasState() {
				s.Set(model{Form: form{Errors: map[string]string{}}})
			}
			return nil
		}),
	)
	if err != nil {
		return nil, err
	}

	// Validate the form.
	v.HandleEvent(validate, func(_ context.Context, s *live.SocketOf[model], p live.Params) error {
		vm := validateMessage(p.String("task"))
		s.Update(func(m *model) {
			m.Form = form{Errors: map[string]string{}}
			if vm != "" {
				m.Form.Errors["message"] = vm
			}
		})
		return nil
	})

	// Handle form saving.
	v.HandleEvent(save, func(_ context.Context, s *live.SocketOf[model], p live.Params) error {
		ts := p.String("task")
		vm := validateMessage(ts)
		complete := p.Checkbox("complete")
		s.Update(func(m *model) {
			m.Form = form{Errors: map[string]string{}}
			if vm != "" {
				m.Form.Errors["message"] = vm
				return
			}
			m.Tasks = append(slices.Clone(m.Tasks), task{
				ID:       live.NewID(),
				Name:     ts,
				Complete: complete,
			})
		})
		return nil
	})

	// Handle completing tasks.
	v.HandleEvent(done, func(_ context.Context, s *live.SocketOf[model], p live.Params) error {
		id := p.String("id")
		s.Update(func(m *model) {
			m.Form = form{Errors: map[string]string{}}
			m.Tasks = slices.Clone(m.Tasks)
			for idx, item := range m.Tasks {
				if item.ID == id {
					m.Tasks[idx].Complete = !item.Complete
					break
				}
			}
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
