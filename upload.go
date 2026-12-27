package live

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode"
)

const upKey = "uploads"

// uploadRenderInterval is the minimum time between two progress renders of a
// socket while a file is being received.
const uploadRenderInterval = 100 * time.Millisecond

// sniffLen is the number of bytes http.DetectContentType considers.
const sniffLen = 512

type UploadError struct {
	additional string
	err        error
}

func (u *UploadError) Error() string {
	if u.additional != "" {
		return fmt.Sprintf("%s: %s", u.additional, u.err)
	}
	return fmt.Sprintf("%s", u.err)
}

func (u *UploadError) Unwrap() error {
	return u.err
}

var (
	ErrUploadNotFound     = errors.New("uploads not found")
	ErrUploadTooLarge     = errors.New("upload too large")
	ErrUploadNotAccepted  = errors.New("upload not accepted")
	ErrUploadTooManyFiles = errors.New("upload too many files")
	ErrUploadMalformed    = errors.New("upload malformed")
)

// UploadConfig describes an upload to accept on the socket.
type UploadConfig struct {
	// The form input name to accept from.
	Name string
	// The max number of files to allow to be uploaded.
	MaxFiles int
	// The maximum size of each file to accept, in bytes. Zero means no limit
	// other than the engine's MaxUploadSize.
	MaxSize int64
	// Which types of file to accept, as media types such as "image/png".
	// A type ending in "/*" accepts every subtype, for example "image/*", and
	// "*/*" accepts everything. Parameters such as "; charset=utf-8" are
	// ignored. Received files are checked against the type detected from
	// their content. Without a DetectContentType, the type the browser claims
	// must match too, so a file is refused before it is sent.
	Accept []string
	// DetectContentType returns the media type of a file from its first 512
	// bytes (fewer for a smaller file, none for an empty one). It defaults to
	// http.DetectContentType, which knows a limited set of types: use your own
	// to accept types it cannot tell apart, such as office documents or CSV
	// files. When it is set, only its answer is checked against Accept.
	DetectContentType func(head []byte) string
}

func (c *UploadConfig) detect(head []byte) string {
	if c.DetectContentType != nil {
		return c.DetectContentType(head)
	}
	return http.DetectContentType(head)
}

// detectSafely is detect, turning a panic in DetectContentType into an error.
func (c *UploadConfig) detectSafely(head []byte) (typ string, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("DetectContentType panic: %v", rec)
		}
	}()
	return c.detect(head), nil
}

func (c *UploadConfig) accepts(contentType string) bool {
	return acceptsType(c.Accept, contentType)
}

// acceptsClaimed reports whether a type a browser claims for a file may be
// accepted, so files that cannot be are refused before they are sent. A
// missing claim, or a config with its own DetectContentType, defers the
// decision to the content.
func (c *UploadConfig) acceptsClaimed(contentType string) bool {
	return contentType == "" || c.DetectContentType != nil || c.accepts(contentType)
}

// acceptsType reports whether contentType matches one of accept, ignoring
// case and media type parameters. An empty accept list accepts everything.
func acceptsType(accept []string, contentType string) bool {
	if len(accept) == 0 {
		return true
	}
	got := baseMediaType(contentType)
	if got == "" {
		return false
	}
	for _, a := range accept {
		want := baseMediaType(a)
		switch {
		case want == "":
			continue
		case want == "*/*" || want == "*":
			return true
		case strings.HasSuffix(want, "/*"):
			if strings.HasPrefix(got, strings.TrimSuffix(want, "*")) {
				return true
			}
		case want == got:
			return true
		}
	}
	return false
}

func baseMediaType(v string) string {
	mt, _, _ := strings.Cut(v, ";")
	return strings.ToLower(strings.TrimSpace(mt))
}

// Upload describes an upload from the client.
type Upload struct {
	Name         string
	Size         int64
	Type         string
	LastModified string
	Errors       []error
	Progress     float32

	// id identifies the entry, and the copies Socket.Uploads makes of it.
	id uint64
	// key finds the committed file in store.
	key   string
	store UploadStore
	// kept is set by Keep, so ConsumeUploads leaves the file in the store.
	kept      bool
	bytesRead int64
	// ref identifies a file being received over the websocket, 0 otherwise.
	ref uint32
	// wsRef is the ref the file was sent under, kept once it is complete so
	// the client can still cancel it.
	wsRef uint32
}

// File opens the uploaded file from the engine's UploadStore, like Open with
// a context that has no deadline. The caller must close it.
func (u Upload) File() (io.ReadCloser, error) {
	return u.Open(context.Background())
}

// Open opens the uploaded file from the engine's UploadStore. A store may tie
// the reader to ctx, so ctx must last until the reader is closed. It returns an
// error for an upload whose content has not been received. The caller must
// close it.
func (u Upload) Open(ctx context.Context) (io.ReadCloser, error) {
	if u.key == "" || u.store == nil {
		return nil, &UploadError{additional: u.Name, err: ErrUploadIncomplete}
	}
	return u.store.Open(ctx, u.key)
}

// Key returns the key the engine's UploadStore holds the uploaded file under:
// its path for a DiskUploadStore. It is empty until the whole file has been
// received.
func (u Upload) Key() string {
	return u.key
}

// Keep leaves the file in the UploadStore when the ConsumeHandler it is passed
// to returns, for example because it was written straight to where it
// belongs. Its Key then names it, and removing it is up to the application.
func (u *Upload) Keep() {
	u.kept = true
}

// staged reports whether the whole file has been received without error.
func (u *Upload) staged() bool {
	return u.key != "" && u.ref == 0 && len(u.Errors) == 0
}

// UploadContext the context which we render to templates.
type UploadContext map[string][]*Upload

// HasErrors does the upload context have any errors.
func (u UploadContext) HasErrors() bool {
	for _, uploads := range u {
		for _, u := range uploads {
			if len(u.Errors) > 0 {
				return true
			}
		}
	}
	return false
}

// ValidateUploads checks proposed uploads for errors, should be called
// in a validation check function.
//
// Files that are already being received, or have been received, keep their
// entry for as long as the form still lists them, so a validation that runs
// during an upload does not cancel it.
func ValidateUploads(s *Socket, p Params) {
	input, ok := p[upKey].(map[string]any)
	if !ok {
		s.ClearUploads()
		slog.Warn("validate uploads", "err", ErrUploadNotFound)
		return
	}

	next := UploadContext{}
	for _, c := range s.UploadConfigs() {
		uploads, ok := input[c.Name].([]any)
		if !ok {
			next[c.Name] = append(next[c.Name], &Upload{Errors: []error{ErrUploadNotFound}})
			continue
		}
		if c.MaxFiles > 0 && len(uploads) > c.MaxFiles {
			next[c.Name] = append(next[c.Name], &Upload{Errors: []error{&UploadError{err: ErrUploadTooManyFiles}}})
		}
		for _, u := range uploads {
			f, ok := u.(map[string]any)
			if !ok {
				next[c.Name] = append(next[c.Name], &Upload{Errors: []error{&UploadError{err: ErrUploadNotFound}}})
				continue
			}
			u := &Upload{
				Name: cleanUploadName(mapString(f, "name")),
				Size: mapInt64(f, "size"),
				Type: mapString(f, "type"),
			}

			// Check size.
			if c.MaxSize > 0 && u.Size > c.MaxSize {
				u.Errors = append(u.Errors, &UploadError{err: ErrUploadTooLarge})
			}

			// Check Accept. Browsers leave the type empty when they do not
			// know it, the content is checked when it arrives.
			if !c.acceptsClaimed(u.Type) {
				u.Errors = append(u.Errors, &UploadError{err: ErrUploadNotAccepted})
			}
			next[c.Name] = append(next[c.Name], u)
		}
	}
	s.replaceValidatedUploads(next)
}

// ConsumeHandler callback type when uploads are consumed.
type ConsumeHandler func(u *Upload) error

// ConsumeUploads helper function to consume the staged uploads.
//
// The handler is called once for every file that was received completely and
// without error. Its file is removed from the UploadStore once the handler
// returns, so the handler must copy it, move it (os.Rename of its Key with a
// DiskUploadStore), or call Upload.Keep to keep it. Entries with errors, or
// whose content has not been received, are not passed to the handler: their
// errors are returned instead. All entries for name are cleared.
func ConsumeUploads(s *Socket, name string, ch ConsumeHandler) []error {
	errs := []error{}
	list := s.detachUploads(name)
	// The entries are no longer the socket's: should the handler panic, the
	// files it has not been through are removed here.
	i := 0
	defer func() {
		for ; i < len(list); i++ {
			removeStored(list[i])
		}
	}()
	for ; i < len(list); i++ {
		u := list[i]
		switch {
		case len(u.Errors) > 0:
			errs = append(errs, u.Errors...)
		case !u.staged():
			errs = append(errs, &UploadError{additional: u.Name, err: ErrUploadIncomplete})
		default:
			if err := ch(u); err != nil {
				errs = append(errs, err)
			}
		}
		removeStored(u)
	}
	return errs
}

// WithMaxUploadSize sets the most bytes of files one socket may hold at once,
// see Engine.MaxUploadSize.
func WithMaxUploadSize(size int64) EngineConfig {
	return func(e *Engine) error {
		e.MaxUploadSize = size
		return nil
	}
}

// WithUploadStagingLocation sets the directory of the default DiskUploadStore,
// see Engine.UploadStagingLocation.
func WithUploadStagingLocation(stagingLocation string) EngineConfig {
	return func(e *Engine) error {
		e.UploadStagingLocation = stagingLocation
		return nil
	}
}

// cleanUploadName keeps the last element of a client supplied filename and
// drops control and format characters (such as bidi overrides), so it is
// safe to show and to log. It is not a
// safe path to write to: choose your own name when storing a file.
func cleanUploadName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, name)
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	switch name {
	case ".", "..", "/":
		return ""
	}
	return name
}

// stagingExt returns the extension of name if it is short and alphanumeric,
// so a staged file keeps a useful extension without trusting the client.
func stagingExt(name string) string {
	ext := path.Ext(name)
	if len(ext) < 2 || len(ext) > 16 {
		return ""
	}
	for _, r := range ext[1:] {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return ""
		}
	}
	return ext
}
