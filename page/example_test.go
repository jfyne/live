package page

import (
	"context"
	"net/http"

	"github.com/jfyne/live"
)

// NewGreeter creates a new greeter component.
func NewGreeter(id, name string) (*Component[string], error) {
	return New[string](
		id,
		WithState(name),
		WithHTML[string](`
			<div class="greeter">Hello {{.State}}</div>
			<script src="/live.js"></script>
		`),
	)
}

func Example() {
	h := live.NewHandler(
		WithRoot(func(_ context.Context, _ *live.Socket) (AnyComponent, error) {
			return NewGreeter("hello-id", "World!")
		}),
	)

	http.Handle("/", live.NewHttpHandler(context.Background(), h))
	http.Handle("/live.js", live.Javascript{})
	http.ListenAndServe(":8080", nil)
}
