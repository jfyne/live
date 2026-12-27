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
	"path/filepath"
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

func modelFromSocket(s *live.Socket) model {
	m, ok := s.Assigns().(model)
	if !ok {
		return model{Uploads: []string{}}
	}
	return model{Uploads: slices.Clone(m.Uploads)}
}

// customError formats upload validation errors.
func customError(u *live.Upload, err error) string {
	var msg []string
	if u.Name != "" {
		msg = append(msg, u.Name)
	}
	switch {
	case errors.Is(err, live.ErrUploadTooLarge):
		msg = append(msg, "This is a custom too large message: "+err.Error())
	case errors.Is(err, live.ErrUploadTooManyFiles):
		msg = append(msg, "This is a custom too many files message: "+err.Error())
	default:
		msg = append(msg, err.Error())
	}
	return strings.Join(msg, " - ")
}

func safeFilename(name string) (string, error) {
	base := filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	if base == "" || base == "." || base == ".." || base == "/" {
		return "", fmt.Errorf("invalid upload filename %q", name)
	}
	return base, nil
}

func newHandler(staticPath string) (*live.Handler, error) {
	// Register template helpers to provide custom upload error messages.
	t, err := examples.ParseTemplates(viewHTML, template.FuncMap{
		"customError": customError,
	})
	if err != nil {
		return nil, err
	}

	h := live.NewHandler(live.WithTemplateRenderer(t))

	// AllowUploads configures what files are accepted on this socket.
	h.MountHandler = func(ctx context.Context, s *live.Socket) (any, error) {
		s.AllowUploads(&live.UploadConfig{
			Name:     "photos",
			MaxFiles: 3,
			MaxSize:  1 * 1024 * 1024,
			Accept:   []string{"image/png"},
		})
		return modelFromSocket(s), nil
	}

	// On form change we validate upload metadata.
	h.HandleEvent(validate, func(ctx context.Context, s *live.Socket, p live.Params) (any, error) {
		m := modelFromSocket(s)
		live.ValidateUploads(s, p)
		return m, nil
	})

	// On form save, the client posts the files first and then sends this event.
	// ConsumeUploads moves the staged files into staticPath safely.
	h.HandleEvent(save, func(ctx context.Context, s *live.Socket, p live.Params) (any, error) {
		m := modelFromSocket(s)

		root, err := os.OpenRoot(staticPath)
		if err != nil {
			return m, fmt.Errorf("open upload directory: %w", err)
		}
		defer root.Close()

		errs := live.ConsumeUploads(s, "photos", func(u *live.Upload) error {
			name, err := safeFilename(u.Name)
			if err != nil {
				return err
			}

			file, err := u.File()
			if err != nil {
				return err
			}
			defer func() {
				file.Close()
				os.Remove(file.Name())
			}()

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

			m.Uploads = append(m.Uploads, name)
			return nil
		})
		if len(errs) > 0 {
			return m, errors.Join(errs...)
		}

		return m, nil
	})

	return h, nil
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
		// Only allow a total of 10MBs to be uploaded.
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
