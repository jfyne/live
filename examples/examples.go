package examples

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// RootHTML is the shared base HTML layout used by the standard examples.
//
//go:embed root.html
var RootHTML string

// ParseTemplates parses the shared RootHTML layout together with viewHTML,
// registering any supplied template function maps beforehand.
func ParseTemplates(viewHTML string, funcs ...template.FuncMap) (*template.Template, error) {
	t := template.New("root.html")
	for _, fm := range funcs {
		t.Funcs(fm)
	}
	if _, err := t.Parse(RootHTML); err != nil {
		return nil, fmt.Errorf("parse root template: %w", err)
	}
	if _, err := t.Parse(viewHTML); err != nil {
		return nil, fmt.Errorf("parse view template: %w", err)
	}
	return t, nil
}

// Serve runs an HTTP server on addr until ctx is canceled, then shuts it down
// gracefully with a 5-second timeout.
func Serve(ctx context.Context, addr string, handler http.Handler) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.ListenAndServe()
	}()

	url := "http://" + addr
	if strings.HasPrefix(addr, ":") {
		url = "http://localhost" + addr
	}
	slog.Info("server", "link", url)

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
