package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path"
	"slices"
	"strings"
	"syscall"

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
	Uploads []string
}

// customError formats upload validation errors.
func customError(u *live.Upload, err error) string {
	var msg []string
	text := err.Error()
	if u.Name != "" {
		msg = append(msg, u.Name)
		// Errors about a file received over the websocket already name it.
		text = strings.TrimPrefix(text, u.Name+": ")
	}
	switch {
	case errors.Is(err, live.ErrUploadTooLarge):
		msg = append(msg, "This is a custom too large message: "+text)
	case errors.Is(err, live.ErrUploadTooManyFiles):
		msg = append(msg, "This is a custom too many files message: "+text)
	default:
		msg = append(msg, text)
	}
	return strings.Join(msg, " - ")
}

func safeFilename(name string) (string, error) {
	base := path.Base(strings.ReplaceAll(name, "\\", "/"))
	if base == "" || base == "." || base == ".." || base == "/" {
		return "", fmt.Errorf("invalid upload filename %q", name)
	}
	stem := strings.TrimSuffix(base, path.Ext(base))
	if stem == "" || stem == "." || stem == ".." {
		return "", fmt.Errorf("invalid upload filename %q", name)
	}
	return stem + ".png", nil
}

func newHandler(staticPath string) (*live.Handler, error) {
	// Register template helpers to provide custom upload error messages.
	t, err := examples.ParseTemplates(viewHTML, template.FuncMap{
		"customError": customError,
	})
	if err != nil {
		return nil, err
	}

	v, err := live.NewView[model](
		live.WithViewTemplate[model](t),
		live.WithViewMount(func(_ context.Context, s *live.SocketOf[model]) error {
			// AllowUploads configures what files are accepted on this socket.
			s.AllowUploads(&live.UploadConfig{
				Name:     "photos",
				MaxFiles: 3,
				MaxSize:  1 * 1024 * 1024,
				Accept:   []string{"image/png"},
			})
			return nil
		}),
	)
	if err != nil {
		return nil, err
	}

	// On form change we validate upload metadata.
	v.HandleEvent(validate, func(_ context.Context, s *live.SocketOf[model], p live.Params) error {
		live.ValidateUploads(s.Socket, p)
		return nil
	})

	// On form save, the client uploads the files over the websocket first and
	// then sends this event. ConsumeUploads hands over each staged file, which
	// is copied into staticPath under a safe name. The staged file is removed
	// once the callback returns.
	v.HandleEvent(save, func(_ context.Context, s *live.SocketOf[model], _ live.Params) error {
		root, err := os.OpenRoot(staticPath)
		if err != nil {
			return fmt.Errorf("open upload directory: %w", err)
		}
		defer root.Close()

		var saved []string
		errs := live.ConsumeUploads(s.Socket, "photos", func(u *live.Upload) error {
			name, err := safeFilename(u.Name)
			if err != nil {
				return err
			}

			file, err := u.File()
			if err != nil {
				return err
			}
			defer file.Close()

			dst, err := root.Create(name)
			if err != nil {
				return err
			}
			if _, err := io.Copy(dst, file); err != nil {
				dst.Close()
				return err
			}
			if err := dst.Close(); err != nil {
				return err
			}

			saved = append(saved, name)
			return nil
		})
		if len(saved) > 0 {
			s.Update(func(m *model) {
				m.Uploads = append(slices.Clone(m.Uploads), saved...)
			})
		}
		if len(errs) > 0 {
			return errors.Join(errs...)
		}

		return nil
	})

	return v.Handler(), nil
}

func newMux(ctx context.Context, staticPath string) (http.Handler, error) {
	h, err := newHandler(staticPath)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("/", live.NewHttpHandler(
		ctx,
		h,
		// Allow at most 10MB staged per socket at once.
		live.WithMaxUploadSize(10*1024*1024),
	))
	fs := http.FileServer(http.Dir(staticPath))
	mux.Handle("/static/", http.StripPrefix("/static/", fs))
	mux.Handle("/live.js", live.Javascript{})
	mux.Handle("/auto.js.map", live.JavascriptMap{})
	return mux, nil
}

func run(ctx context.Context) error {
	staticPath, err := os.MkdirTemp("", "static-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staticPath)

	mux, err := newMux(ctx, staticPath)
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
