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

func autocompleteFromSocket(s *live.Socket) Autocomplete {
	a, ok := s.Assigns().(Autocomplete)
	if !ok {
		return Autocomplete{}
	}
	return Autocomplete{
		Suggestions: slices.Clone(a.Suggestions),
		Selected:    slices.Clone(a.Selected),
	}
}

func newHandler() (*live.Handler, error) {
	t, err := template.ParseFS(templatesFS, "root.html", "view.html")
	if err != nil {
		return nil, fmt.Errorf("parse alpine templates: %w", err)
	}

	h := live.NewHandler(live.WithTemplateRenderer(t))

	h.MountHandler = func(ctx context.Context, s *live.Socket) (any, error) {
		return autocompleteFromSocket(s), nil
	}

	h.HandleEvent(suggest, func(ctx context.Context, s *live.Socket, p live.Params) (any, error) {
		a := autocompleteFromSocket(s)
		a.Suggestions = nil
		search := p.String("search")
		for _, i := range defaultItems {
			if i.Match(search) {
				a.Suggestions = append(a.Suggestions, i)
			}
		}
		return a, nil
	})

	h.HandleEvent(selected, func(ctx context.Context, s *live.Socket, p live.Params) (any, error) {
		a := autocompleteFromSocket(s)
		id := p.String("id")
		// Don't select the same option more than once.
		if slices.ContainsFunc(a.Selected, func(i item) bool { return i.ID == id }) {
			return a, nil
		}
		if idx := slices.IndexFunc(defaultItems, func(i item) bool { return i.ID == id }); idx >= 0 {
			a.Selected = append(a.Selected, defaultItems[idx])
		}
		return a, nil
	})

	h.HandleEvent(submit, func(ctx context.Context, s *live.Socket, _ live.Params) (any, error) {
		return autocompleteFromSocket(s), nil
	})

	return h, nil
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
