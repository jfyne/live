package live

import (
	"errors"
	"io"
	"os"
	"path/filepath"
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

func TestValidateAndConsumeUploads(t *testing.T) {
	ctx := t.Context()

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

	// ConsumeUploads invokes handler for staged files, collects errors,
	// removes staged files, and clears uploads.
	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "sample.txt")
	badFile := filepath.Join(tmpDir, "bad.txt")
	for _, p := range []string{tmpFile, badFile} {
		if err := os.WriteFile(p, []byte("payload"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s.ClearUploads()
	s.AssignUpload("photos", &Upload{Name: "ok.txt", key: tmpFile, store: DiskUploadStore{}})
	s.AssignUpload("photos", &Upload{Name: "bad.txt", key: badFile, store: DiskUploadStore{}})
	s.AssignUpload("photos", &Upload{Name: "unstaged.txt"})
	s.AssignUpload("photos", &Upload{Name: "invalid.txt", Errors: []error{ErrUploadTooLarge}})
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
	if len(errs) != 3 || errs[0].Error() != "consume failed" || !errors.Is(errs[1], ErrUploadIncomplete) || !errors.Is(errs[2], ErrUploadTooLarge) {
		t.Errorf("errs = %v, want [consume failed, incomplete, too large]", errs)
	}
	for _, p := range []string{tmpFile, badFile} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("staged file %s not removed after consume: %v", p, err)
		}
	}
	if len(s.Uploads()["photos"]) != 0 {
		t.Errorf("expected uploads cleared after consume, got %+v", s.Uploads()["photos"])
	}
}
