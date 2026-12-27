package live

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// uploadStoreTimeout bounds the store calls that clean up after an upload,
// which run without a request to take a deadline from.
const uploadStoreTimeout = time.Minute

// UploadStore holds uploaded files from the moment their content is accepted
// until they are consumed or discarded. The engine uses a DiskUploadStore
// unless Engine.UploadStore is set, for example to one that writes to cloud
// storage.
//
// A store is used by many sockets at once, so its methods must be safe for
// concurrent use. Keys are made by the store and never come from a client.
type UploadStore interface {
	// Create starts a file. Its content is written to the returned writer
	// as it arrives, then the writer is committed or aborted. ctx is
	// cancelled once the file is complete or discarded (cancelled by the
	// client, replaced, or its connection closed), so a writer that waits
	// on ctx never holds those up. Writes run on the socket's event
	// processor: the socket's later events wait for them, which slows a
	// client down to the speed of the store.
	Create(ctx context.Context, info UploadInfo) (UploadWriter, error)
	// Open reads a committed file.
	Open(ctx context.Context, key string) (io.ReadCloser, error)
	// Remove deletes a committed file. A file that no longer exists, for
	// example because a ConsumeHandler moved it, is not an error.
	//
	// Abort and Remove run synchronously when files are discarded, from
	// handlers (ClearUploads, ValidateUploads, ConsumeUploads) and when a
	// socket is deleted, each with a one minute deadline: keep them quick.
	// A failed Remove is logged and not retried, so give a remote store's
	// staging area a lifecycle rule that deletes old files.
	Remove(ctx context.Context, key string) error
}

// UploadWriter receives the content of one file. Write is called with the
// chunks in order, never concurrently, and is followed by exactly one Commit
// or Abort. Abort may follow a failed Write or Commit. Write must return once
// the context given to Create is done.
type UploadWriter interface {
	io.Writer
	// Commit is called after the last byte has been written, with the
	// context given to Create. It returns the key, never empty, that Open
	// and Remove find the file by.
	Commit(ctx context.Context) (key string, err error)
	// Abort discards the file. The context given to Create has been
	// cancelled by then, so a writer bound to it has already stopped;
	// Abort gets a fresh context for any cleanup it must do.
	Abort(ctx context.Context) error
}

// UploadInfo describes a file an UploadStore is asked to hold.
type UploadInfo struct {
	// SocketID is the socket the file was uploaded on.
	SocketID SocketID
	// Field is the name of the UploadConfig the file belongs to.
	Field string
	// Name is the client's filename with directories and control
	// characters removed. Do not use it as a key or path unchecked.
	Name string
	// Size is the size of the file in bytes.
	Size int64
	// Type is the media type detected from the file's content.
	Type string
}

// DiskUploadStore stores uploads as files in a directory on the local disk.
// Its keys are file paths, so a ConsumeHandler may move a file with os.Rename
// to keep it.
type DiskUploadStore struct {
	// Dir is the directory files are written to, made if it is missing. It
	// defaults to the OS temp directory. Files are named "live-upload-*":
	// any left there by a crash can be removed when no engine is running.
	Dir string
}

// Create makes the file, empty, in Dir.
func (d DiskUploadStore) Create(_ context.Context, info UploadInfo) (UploadWriter, error) {
	dir := d.Dir
	if dir == "" {
		dir = os.TempDir()
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, "live-upload-*"+stagingExt(info.Name))
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(f.Name())
		return nil, err
	}
	return &diskWriter{path: f.Name()}, nil
}

// Open opens the file at key.
func (d DiskUploadStore) Open(_ context.Context, key string) (io.ReadCloser, error) {
	return os.Open(key)
}

// Remove removes the file at key.
func (d DiskUploadStore) Remove(_ context.Context, key string) error {
	return removeFile(key)
}

// diskWriter appends to a file, opening it only while a chunk is written so
// files waiting for content hold no file descriptor.
type diskWriter struct {
	path string
}

func (w *diskWriter) Write(p []byte) (int, error) {
	f, err := os.OpenFile(w.path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return 0, err
	}
	n, werr := f.Write(p)
	cerr := f.Close()
	return n, errors.Join(werr, cerr)
}

func (w *diskWriter) Commit(context.Context) (string, error) {
	return filepath.Abs(w.path)
}

func (w *diskWriter) Abort(context.Context) error {
	return removeFile(w.path)
}

func removeFile(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// uploadStore is the store files are written to.
func (e *Engine) uploadStore() UploadStore {
	if e == nil {
		return DiskUploadStore{}
	}
	if e.UploadStore != nil {
		return e.UploadStore
	}
	return DiskUploadStore{Dir: e.UploadStagingLocation}
}

// WithUploadStore sets the store uploaded files are written to, see
// Engine.UploadStore.
func WithUploadStore(store UploadStore) EngineConfig {
	return func(e *Engine) error {
		e.UploadStore = store
		return nil
	}
}

// removeStored removes the committed file of u from its store, unless the
// file was kept.
func removeStored(u *Upload) {
	if u == nil || u.key == "" || u.store == nil || u.kept {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), uploadStoreTimeout)
	defer cancel()
	if err := u.store.Remove(ctx, u.key); err != nil {
		slog.Warn("remove staged upload", "key", u.key, "err", err)
	}
}
