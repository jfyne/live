package page

import (
	"bytes"
	"html/template"
	"io"

	"github.com/jfyne/live"
)

// RenderFunc adapts a writer callback to gomponents-style Render(io.Writer) error.
type RenderFunc func(io.Writer) error

// Render invokes the render callback writing into w.
func (r RenderFunc) Render(w io.Writer) error {
	return r(w)
}

// RenderContext carries typed state, uploads, and child-rendering helpers to a
// component's renderer.
type RenderContext[S any] struct {
	ID      string
	State   S
	Uploads live.UploadContext
	Socket  *live.Socket

	rc *live.RenderContext
}

// Event scopes an event name to this component instance.
func (rc RenderContext[S]) Event(name string) string {
	return rc.ID + eventSeparator + name
}

// Render renders a child component to template.HTML for safe composition inside
// html/template without escaping or swallowing errors.
func (rc RenderContext[S]) Render(child AnyComponent) (template.HTML, error) {
	if child == nil {
		return "", nil
	}
	var buf bytes.Buffer
	if err := child.render(&buf, rc.rc); err != nil {
		return "", err
	}
	return template.HTML(buf.String()), nil
}

// Node wraps a child component in a RenderFunc (compatible with gomponents.Node)
// that streams directly to w while propagating uploads.
func (rc RenderContext[S]) Node(child AnyComponent) RenderFunc {
	return RenderFunc(func(w io.Writer) error {
		if child == nil {
			return nil
		}
		return child.render(w, rc.rc)
	})
}

// Write renders a child component directly into w while propagating uploads.
func (rc RenderContext[S]) Write(w io.Writer, child AnyComponent) error {
	if child == nil {
		return nil
	}
	return child.render(w, rc.rc)
}
