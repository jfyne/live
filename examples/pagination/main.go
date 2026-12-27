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

func (l list) HasPrev() bool {
	return l.Page > 0
}

func (l list) HasNext() bool {
	return l.Page >= 0 && l.TotalPages > 0 && l.Page < l.TotalPages-1
}

func (l list) PrevPage() int {
	if l.Page <= 0 {
		return 0
	}
	return l.Page - 1
}

func (l list) NextPage() int {
	if !l.HasNext() {
		return max(l.TotalPages-1, 0)
	}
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
	if page < 0 || page > len(items)/itemsPerPage {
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
	v, err := live.NewView[list](
		live.WithViewTemplate[list](t),
		live.WithViewMount(func(_ context.Context, s *live.SocketOf[list]) error {
			s.Update(func(l *list) {
				l.TotalPages = totalPages
			})
			return nil
		}),
	)
	if err != nil {
		return nil, err
	}

	// HandleParams runs after mount with URL query string parameters, and again
	// whenever the query string changes on the page.
	v.HandleParams(func(_ context.Context, s *live.SocketOf[list], p live.Params) error {
		page := p.Int("page")
		pageItems := getPageOfItems(items, page)
		s.Update(func(l *list) {
			l.TotalPages = totalPages
			l.Page = page
			l.Items = pageItems
		})
		return nil
	})

	// Alternative method to navigate using a server-side URL patch event.
	v.HandleEvent(nextPage, func(_ context.Context, s *live.SocketOf[list], p live.Params) error {
		vals := url.Values{}
		vals.Set("page", strconv.Itoa(p.Int("page")))
		s.PatchURL(vals)
		return nil
	})

	return v.Handler(), nil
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
