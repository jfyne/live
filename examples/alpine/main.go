package main

import (
	"context"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/jfyne/live"
	"github.com/jfyne/live/examples"
)

//go:generate npm run prepare

//go:embed all:dist
var staticFS embed.FS

//go:embed root.html view.html
var templatesFS embed.FS

const (
	submit   = "submit"
	suggest  = "suggest"
	selected = "selected"
)

type item struct {
	ID   string
	Name string
}

var defaultItems = []item{
	{ID: "1", Name: "Item One"},
	{ID: "2", Name: "Item Two"},
	{ID: "3", Name: "Item Three"},
	{ID: "4", Name: "Item Four"},
	{ID: "5", Name: "Item Five"},
}

func (i item) Match(search string) bool {
	s := strings.ToLower(search)
	return strings.Contains(strings.ToLower(i.Name), s) ||
		strings.Contains(strings.ToLower(i.ID), s)
}

type Autocomplete struct {
	Suggestions []item
	Selected    []item
}

func newHandler() (*live.Handler, error) {
	t, err := template.ParseFS(templatesFS, "root.html", "view.html")
	if err != nil {
		return nil, fmt.Errorf("parse alpine templates: %w", err)
	}

	v, err := live.NewView[Autocomplete](live.WithViewTemplate[Autocomplete](t))
	if err != nil {
		return nil, err
	}

	v.HandleEvent(suggest, func(_ context.Context, s *live.SocketOf[Autocomplete], p live.Params) error {
		search := p.String("search")
		var matches []item
		for _, i := range defaultItems {
			if i.Match(search) {
				matches = append(matches, i)
			}
		}
		s.Update(func(a *Autocomplete) {
			a.Suggestions = matches
		})
		return nil
	})

	v.HandleEvent(selected, func(_ context.Context, s *live.SocketOf[Autocomplete], p live.Params) error {
		id := p.String("id")
		idx := slices.IndexFunc(defaultItems, func(i item) bool { return i.ID == id })
		if idx < 0 {
			return nil
		}
		s.Update(func(a *Autocomplete) {
			// Don't select the same option more than once.
			if slices.ContainsFunc(a.Selected, func(i item) bool { return i.ID == id }) {
				return
			}
			a.Selected = append(slices.Clone(a.Selected), defaultItems[idx])
		})
		return nil
	})

	v.HandleEvent(submit, func(_ context.Context, _ *live.SocketOf[Autocomplete], _ live.Params) error {
		return nil
	})

	return v.Handler(), nil
}

func newMux(ctx context.Context) (http.Handler, error) {
	h, err := newHandler()
	if err != nil {
		return nil, err
	}
	distFS, err := fs.Sub(staticFS, "dist")
	if err != nil {
		return nil, fmt.Errorf("open embedded dist: %w", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", live.NewHttpHandler(ctx, h))
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServerFS(distFS)))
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
