package main

import (
	"context"
	_ "embed"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"syscall"

	"github.com/jfyne/live"
	"github.com/jfyne/live/examples"
)

const (
	nextPage     = "next-page"
	itemCount    = 100
	itemsPerPage = 5
)

//go:embed view.html
var viewHTML string

type list struct {
	Items      []string
	Page       int
	TotalPages int
}

func listFromSocket(s *live.Socket, totalPages int) list {
	l, ok := s.Assigns().(list)
	if !ok {
		return list{TotalPages: totalPages}
	}
	l.TotalPages = totalPages
	return l
}

func (l list) HasPrev() bool {
	return l.Page > 0
}

func (l list) HasNext() bool {
	return l.Page+1 < l.TotalPages
}

func (l list) PrevPage() int {
	if l.Page <= 0 {
		return 0
	}
	return l.Page - 1
}

func (l list) NextPage() int {
	return l.Page + 1
}

func newItems(count int) []string {
	items := make([]string, count)
	for i := range count {
		items[i] = fmt.Sprintf("This is item %d", i)
	}
	return items
}

// getPageOfItems returns a slice of items for the given zero-based page index.
// In production this would query a service or database.
func getPageOfItems(items []string, page int) []string {
	if page < 0 {
		return nil
	}
	start := page * itemsPerPage
	if start >= len(items) {
		return nil
	}
	end := min(start+itemsPerPage, len(items))
	return slices.Clone(items[start:end])
}

func newHandler(items []string) (*live.Handler, error) {
	t, err := examples.ParseTemplates(viewHTML)
	if err != nil {
		return nil, err
	}

	totalPages := (len(items) + itemsPerPage - 1) / itemsPerPage
	h := live.NewHandler(live.WithTemplateRenderer(t))

	h.MountHandler = func(ctx context.Context, s *live.Socket) (any, error) {
		return listFromSocket(s, totalPages), nil
	}

	// HandleParams runs after mount with URL query string parameters, and again
	// whenever the query string changes on the page.
	h.HandleParams(func(ctx context.Context, s *live.Socket, p live.Params) (any, error) {
		l := listFromSocket(s, totalPages)
		l.Page = p.Int("page")
		l.Items = getPageOfItems(items, l.Page)
		return l, nil
	})

	// Alternative method to navigate using a server-side URL patch event.
	h.HandleEvent(nextPage, func(ctx context.Context, s *live.Socket, p live.Params) (any, error) {
		v := url.Values{}
		v.Set("page", strconv.Itoa(p.Int("page")))
		s.PatchURL(v)
		return s.Assigns(), nil
	})

	return h, nil
}

func newMux(ctx context.Context) (http.Handler, error) {
	h, err := newHandler(newItems(itemCount))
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
