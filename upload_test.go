package live

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestUploadErrorAndContext(t *testing.T) {
	e1 := &UploadError{err: ErrUploadTooLarge}
	if e1.Error() != ErrUploadTooLarge.Error() {
		t.Errorf("Error() = %q, want %q", e1.Error(), ErrUploadTooLarge.Error())
	}
	if !errors.Is(e1, ErrUploadTooLarge) {
		t.Error("expected Unwrap to match ErrUploadTooLarge")
	}

	e2 := &UploadError{additional: "photo.png", err: ErrUploadNotAccepted}
	if e2.Error() != "photo.png: "+ErrUploadNotAccepted.Error() {
		t.Errorf("Error() = %q", e2.Error())
	}

	uc := UploadContext{"a": {{Name: "ok"}}}
	if uc.HasErrors() {
		t.Error("expected HasErrors() == false")
	}
	uc["b"] = []*Upload{{Errors: []error{ErrUploadTooLarge}}}
	if !uc.HasErrors() {
		t.Error("expected HasErrors() == true")
	}
}

func TestUploadProgressWrite(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	e := NewHttpHandler(ctx, staticHandler())
	s := NewSocket(ctx, e, "u")

	// Zero-size upload sets Progress = 1 without NaN/Inf.
	uZero := &Upload{Name: "empty.txt", Size: 0}
	pZero := &UploadProgress{Upload: uZero, Engine: e, Socket: s}
	n, err := pZero.Write([]byte("abc"))
	if err != nil || n != 3 {
		t.Fatalf("Write = (%d, %v), want (3, nil)", n, err)
	}
	if uZero.Progress != 1 {
		t.Errorf("Progress = %v, want 1", uZero.Progress)
	}

	// Normal progress and concurrent render under -race.
	u := &Upload{Name: "big.txt", Size: 100}
	s.AssignUpload("f", u)
	p := &UploadProgress{Upload: u, Engine: e, Socket: s}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 20 {
			_, _ = p.Write([]byte("12345"))
		}
	}()
	go func() {
		defer wg.Done()
		for range 20 {
			_ = s.Render(ctx)
		}
	}()
	wg.Wait()
	if u.Progress != 1 {
		t.Errorf("final Progress = %v, want 1", u.Progress)
	}

	// Render error in UploadProgress is logged without returning error.
	eErr := NewHttpHandler(ctx, NewHandler())
	sErr := NewSocket(ctx, eErr, "ue")
	pErr := &UploadProgress{Upload: &Upload{Size: 10}, Engine: eErr, Socket: sErr}
	if _, err := pErr.Write([]byte("hi")); err != nil {
		t.Errorf("unexpected error from Write: %v", err)
	}
}

func TestValidateAndConsumeUploads(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	e := NewHttpHandler(ctx, staticHandler())
	s := NewSocket(ctx, e, "v")
	s.AllowUploads(&UploadConfig{
		Name:     "photos",
		MaxFiles: 1,
		MaxSize:  10,
		Accept:   []string{"image/png"},
	})

	// Missing uploads key clears existing uploads and returns cleanly.
	s.AssignUpload("photos", &Upload{Name: "stale.png"})
	ValidateUploads(s, Params{})
	if len(s.Uploads()) != 0 {
		t.Errorf("expected cleared uploads, got %v", s.Uploads())
	}

	// Missing field entry assigns ErrUploadNotFound.
	ValidateUploads(s, Params{"uploads": map[string]any{}})
	got := s.Uploads()["photos"]
	if len(got) != 1 || !errors.Is(got[0].Errors[0], ErrUploadNotFound) {
		t.Fatalf("expected ErrUploadNotFound, got %+v", got)
	}

	// Too many files + invalid item + too large + bad type: unnamed errors must NOT overwrite each other.
	ValidateUploads(s, Params{
		"uploads": map[string]any{
			"photos": []any{
				"not-a-map",
				map[string]any{"name": "big.jpg", "size": int64(20), "type": "image/jpeg"},
			},
		},
	})
	got = s.Uploads()["photos"]
	if len(got) != 3 {
		t.Fatalf("expected 3 entries (too many, not found, file error), got %d: %+v", len(got), got)
	}
	if !errors.Is(got[0].Errors[0], ErrUploadTooManyFiles) {
		t.Errorf("got[0] err = %v, want ErrUploadTooManyFiles", got[0].Errors)
	}
	if !errors.Is(got[1].Errors[0], ErrUploadNotFound) {
		t.Errorf("got[1] err = %v, want ErrUploadNotFound", got[1].Errors)
	}
	if len(got[2].Errors) != 2 || !errors.Is(got[2].Errors[0], ErrUploadTooLarge) || !errors.Is(got[2].Errors[1], ErrUploadNotAccepted) {
		t.Errorf("got[2] errs = %v, want too large + not accepted", got[2].Errors)
	}

	// Zero limits disable enforcement.
	s2 := NewSocket(ctx, e, "v2")
	s2.AllowUploads(&UploadConfig{Name: "any"})
	ValidateUploads(s2, Params{
		"uploads": map[string]any{
			"any": []any{
				map[string]any{"name": "a.bin", "size": 999999, "type": "application/octet-stream"},
				map[string]any{"name": "b.bin", "size": 1, "type": "text/plain"},
			},
		},
	})
	if s2.Uploads().HasErrors() {
		t.Errorf("expected no errors for zero limits, got %+v", s2.Uploads())
	}

	// ConsumeUploads on missing key returns empty slice.
	if errs := ConsumeUploads(s, "missing", func(*Upload) error { return nil }); len(errs) != 0 {
		t.Errorf("expected empty errs, got %v", errs)
	}

	// ConsumeUploads invokes handler, collects errors, and clears uploads.
	tmpFile := filepath.Join(t.TempDir(), "sample.txt")
	if err := os.WriteFile(tmpFile, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.ClearUploads()
	s.AssignUpload("photos", &Upload{Name: "ok.txt", internalLocation: tmpFile})
	s.AssignUpload("photos", &Upload{Name: "bad.txt"})
	var seen string
	errs := ConsumeUploads(s, "photos", func(u *Upload) error {
		if u.Name == "bad.txt" {
			return errors.New("consume failed")
		}
		f, err := u.File()
		if err != nil {
			return err
		}
		defer f.Close()
		b, err := io.ReadAll(f)
		if err != nil {
			return err
		}
		seen = string(b)
		return nil
	})
	if seen != "payload" {
		t.Errorf("read %q, want payload", seen)
	}
	if len(errs) != 1 || errs[0].Error() != "consume failed" {
		t.Errorf("errs = %v, want [consume failed]", errs)
	}
	if len(s.Uploads()["photos"]) != 0 {
		t.Errorf("expected uploads cleared after consume, got %+v", s.Uploads()["photos"])
	}
}

func makeMultipart(t *testing.T, field string, files []struct{ name, content string }) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, f := range files {
		fw, err := mw.CreateFormFile(field, f.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(fw, f.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, mw.FormDataContentType()
}

func TestPostUploadsEndToEnd(t *testing.T) {
	staging := t.TempDir()

	newEngine := func(cfg *UploadConfig, maxUpload int64) (*Engine, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		h := staticHandler()
		h.MountHandler = func(context.Context, *Socket) (any, error) { return nil, nil }
		e := NewHttpHandler(ctx, h, WithUploadStagingLocation(staging), WithMaxUploadSize(maxUpload))
		return e, cancel
	}

	t.Run("missing socket id calls ErrorHandler", func(t *testing.T) {
		e, cancel := newEngine(nil, 1024)
		defer cancel()
		body, ct := makeMultipart(t, "file", nil)
		req := httptest.NewRequest(http.MethodPost, "/", body)
		req.Header.Set("Content-Type", ct)
		rr := httptest.NewRecorder()
		e.ServeHTTP(rr, req)
		if rr.Code != http.StatusInternalServerError {
			t.Errorf("status = %d, want 500", rr.Code)
		}
	})

	t.Run("exceeding MaxUploadSize calls ErrorHandler", func(t *testing.T) {
		e, cancel := newEngine(nil, 10)
		defer cancel()
		body, ct := makeMultipart(t, "file", []struct{ name, content string }{{"big.txt", strings.Repeat("a", 512)}})
		req := httptest.NewRequest(http.MethodPost, "/?_psid=s1", body)
		req.Header.Set("Content-Type", ct)
		rr := httptest.NewRecorder()
		e.ServeHTTP(rr, req)
		if rr.Code != http.StatusInternalServerError {
			t.Errorf("status = %d, want 500", rr.Code)
		}
	})

	t.Run("small text file, zero-byte file, and path traversal psid", func(t *testing.T) {
		e, cancel := newEngine(nil, 10*1024)
		defer cancel()
		sock := NewSocket(t.Context(), e, "../../escape")
		sock.AllowUploads(&UploadConfig{
			Name:     "file",
			MaxFiles: 2,
			MaxSize:  1024,
			Accept:   []string{"text/plain; charset=utf-8"},
		})
		e.AddSocket(sock)

		body, ct := makeMultipart(t, "file", []struct{ name, content string }{
			{"hello.txt", "hello"},
			{"empty.txt", ""},
		})
		req := httptest.NewRequest(http.MethodPost, "/?_psid=../../escape", body)
		req.Header.Set("Content-Type", ct)
		rr := httptest.NewRecorder()
		e.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
		}

		ups := sock.Uploads()["file"]
		if len(ups) != 2 {
			t.Fatalf("got %d uploads, want 2", len(ups))
		}
		for _, u := range ups {
			if len(u.Errors) != 0 {
				t.Errorf("upload %s had unexpected errors: %v", u.Name, u.Errors)
			}
			rel, err := filepath.Rel(staging, u.internalLocation)
			if err != nil || strings.HasPrefix(rel, "..") {
				t.Errorf("upload path %q escaped staging %q", u.internalLocation, staging)
			}
		}
		f, err := ups[0].File()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(f)
		f.Close()
		if string(data) != "hello" {
			t.Errorf("file content = %q, want hello", data)
		}
	})

	t.Run("enforces MaxFiles, MaxSize, and Accept", func(t *testing.T) {
		e, cancel := newEngine(nil, 10*1024)
		defer cancel()
		sock := NewSocket(t.Context(), e, "limits")
		sock.AllowUploads(&UploadConfig{
			Name:     "file",
			MaxFiles: 1,
			MaxSize:  4,
			Accept:   []string{"image/png"},
		})
		e.AddSocket(sock)

		// Too many files.
		body, ct := makeMultipart(t, "file", []struct{ name, content string }{
			{"a.png", "1"},
			{"b.png", "2"},
		})
		req := httptest.NewRequest(http.MethodPost, "/?_psid=limits", body)
		req.Header.Set("Content-Type", ct)
		e.ServeHTTP(httptest.NewRecorder(), req)
		ups := sock.Uploads()["file"]
		if len(ups) != 1 || !errors.Is(ups[0].Errors[0], ErrUploadTooManyFiles) {
			t.Errorf("expected ErrUploadTooManyFiles, got %+v", ups)
		}

		// Too large.
		sock.ClearUploads()
		body, ct = makeMultipart(t, "file", []struct{ name, content string }{{"big.txt", "12345"}})
		req = httptest.NewRequest(http.MethodPost, "/?_psid=limits", body)
		req.Header.Set("Content-Type", ct)
		e.ServeHTTP(httptest.NewRecorder(), req)
		ups = sock.Uploads()["file"]
		if len(ups) != 1 || !errors.Is(ups[0].Errors[0], ErrUploadTooLarge) {
			t.Errorf("expected ErrUploadTooLarge, got %+v", ups)
		}

		// Bad MIME type.
		sock.ClearUploads()
		body, ct = makeMultipart(t, "file", []struct{ name, content string }{{"bad.txt", "hi"}})
		req = httptest.NewRequest(http.MethodPost, "/?_psid=limits", body)
		req.Header.Set("Content-Type", ct)
		e.ServeHTTP(httptest.NewRecorder(), req)
		ups = sock.Uploads()["file"]
		if len(ups) != 1 || !errors.Is(ups[0].Errors[0], ErrUploadNotAccepted) {
			t.Errorf("expected ErrUploadNotAccepted, got %+v", ups)
		}
	})

	t.Run("default staging dir and concurrent upload/render", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		e := NewHttpHandler(ctx, staticHandler())
		sock := NewSocket(ctx, e, "default-stage")
		sock.AllowUploads(&UploadConfig{Name: "file", MaxFiles: 1, MaxSize: 1024})
		e.AddSocket(sock)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			body, ct := makeMultipart(t, "file", []struct{ name, content string }{{"x.txt", "hello world"}})
			req := httptest.NewRequest(http.MethodPost, "/?_psid=default-stage", body)
			req.Header.Set("Content-Type", ct)
			e.ServeHTTP(httptest.NewRecorder(), req)
		}()
		go func() {
			defer wg.Done()
			for range 10 {
				_ = sock.Render(ctx)
			}
		}()
		wg.Wait()

		for _, u := range sock.Uploads()["file"] {
			if u.internalLocation != "" {
				os.RemoveAll(filepath.Dir(u.internalLocation))
			}
		}
	})

	t.Run("no files submitted skips staging dir creation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		badStage := filepath.Join(t.TempDir(), "file-not-dir")
		if err := os.WriteFile(badStage, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		e := NewHttpHandler(ctx, staticHandler(), WithUploadStagingLocation(badStage))
		sock := NewSocket(ctx, e, "nofiles")
		sock.AllowUploads(&UploadConfig{Name: "file"})
		e.AddSocket(sock)

		body, ct := makeMultipart(t, "other", nil)
		req := httptest.NewRequest(http.MethodPost, "/?_psid=nofiles", body)
		req.Header.Set("Content-Type", ct)
		rr := httptest.NewRecorder()
		e.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Errorf("status = %d, want 200", rr.Code)
		}

		// With a file, bad staging dir reports error via ErrorHandler.
		body, ct = makeMultipart(t, "file", []struct{ name, content string }{{"a.txt", fmt.Sprint("x")}})
		req = httptest.NewRequest(http.MethodPost, "/?_psid=nofiles", body)
		req.Header.Set("Content-Type", ct)
		rr = httptest.NewRecorder()
		e.ServeHTTP(rr, req)
		if rr.Code != http.StatusInternalServerError {
			t.Errorf("status = %d, want 500", rr.Code)
		}
	})
}
