package live

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"io"

	"golang.org/x/net/html"
)

// RenderContext contains the sockets current data for rendering.
type RenderContext struct {
	Socket  *Socket
	Uploads UploadContext
	Assigns any
}

// renderSocket takes the engine and current socket and renders it to html.
func renderSocket(ctx context.Context, e *Engine, s *Socket) (*html.Node, error) {
	rc := &RenderContext{
		Socket:  s,
		Uploads: s.Uploads(),
		Assigns: s.Assigns(),
	}

	output, err := e.Handler.RenderHandler(ctx, rc)
	if err != nil {
		return nil, fmt.Errorf("render error: %w", err)
	}
	if output == nil {
		return nil, fmt.Errorf("render error: nil reader")
	}
	render, err := html.Parse(output)
	if err != nil {
		return nil, fmt.Errorf("html parse error: %w", err)
	}
	shapeTree(render)

	if s.latestRender() != nil {
		patches, err := Diff(s.latestRender(), render)
		if err != nil {
			return nil, fmt.Errorf("diff error: %w", err)
		}
		if len(patches) != 0 {
			if err := s.Send(EventPatch, patches); err != nil {
				return nil, fmt.Errorf("send patch error: %w", err)
			}
		}
	} else {
		anchorTree(render, newAnchorGenerator())
		if s.canSync {
			var page bytes.Buffer
			if err := html.Render(&page, render); err != nil {
				return nil, fmt.Errorf("html render error: %w", err)
			}
			if err := s.Send(EventPatch, []Patch{{Action: Sync, HTML: page.String()}}); err != nil {
				return nil, fmt.Errorf("send sync patch error: %w", err)
			}
		}
	}

	return render, nil
}

// WithTemplateRenderer set the handler to use an `html/template` renderer.
func WithTemplateRenderer(t *template.Template) HandlerConfig {
	return func(h *Handler) error {
		h.RenderHandler = func(ctx context.Context, rc *RenderContext) (io.Reader, error) {
			var buf bytes.Buffer
			if err := t.Execute(&buf, rc); err != nil {
				return nil, err
			}
			return &buf, nil
		}
		return nil
	}
}
