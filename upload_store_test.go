package live

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// memStore is an UploadStore that keeps files in memory, standing in for
// cloud storage.
type memStore struct {
	mu      sync.Mutex
	next    int
	objects map[string][]byte
	creates []UploadInfo
	aborts  int
	removes []string
	// openDeadline records whether Open's context had a deadline.
	openDeadline []bool

	// createErr fails Create, createPanic makes it panic.
	createErr   error
	createPanic string
	// blockWrites makes Write wait for its context, and reports on
	// writing when it starts.
	blockWrites bool
	writing     chan struct{}
}

func newMemStore() *memStore {
	return &memStore{objects: map[string][]byte{}, writing: make(chan struct{}, 16)}
}

func (m *memStore) Create(ctx context.Context, info UploadInfo) (UploadWriter, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.creates = append(m.creates, info)
	if m.createPanic != "" {
		panic(m.createPanic)
	}
	if m.createErr != nil {
		return nil, m.createErr
	}
	m.next++
	return &memWriter{store: m, ctx: ctx, key: fmt.Sprintf("mem/%s/%d", info.SocketID, m.next)}, nil
}

func (m *memStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, deadline := ctx.Deadline()
	m.openDeadline = append(m.openDeadline, deadline)
	b, ok := m.objects[key]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(&ctxReader{ctx: ctx, r: bytes.NewReader(b)}), nil
}

// ctxReader fails once its context is done, like a cloud storage reader.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func (m *memStore) Remove(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.removes = append(m.removes, key)
	delete(m.objects, key)
	return nil
}

func (m *memStore) count() (objects, creates, aborts int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.objects), len(m.creates), m.aborts
}

type memWriter struct {
	store *memStore
	ctx   context.Context
	key   string
	buf   bytes.Buffer
}

func (w *memWriter) Write(p []byte) (int, error) {
	w.store.mu.Lock()
	block := w.store.blockWrites
	w.store.mu.Unlock()
	if block {
		w.store.writing <- struct{}{}
		<-w.ctx.Done()
		return 0, w.ctx.Err()
	}
	return w.buf.Write(p)
}

func (w *memWriter) Commit(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	w.store.mu.Lock()
	defer w.store.mu.Unlock()
	w.store.objects[w.key] = bytes.Clone(w.buf.Bytes())
	return w.key, nil
}

func (w *memWriter) Abort(ctx context.Context) error {
	if ctx.Err() != nil {
		return errors.New("abort called with a cancelled context")
	}
	w.store.mu.Lock()
	defer w.store.mu.Unlock()
	w.store.aborts++
	return nil
}

func TestUploadStoreCustom(t *testing.T) {
	store := newMemStore()
	us := newUploadServer(t, WithUploadStore(store))
	conn, data := connectPage(t, us.url, "?"+cookieSocketID+"=store-1", "")
	chunk := int(data.Uploads.Chunk)

	photo := pngData(3*chunk + 17)
	doc := []byte("hello")
	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 1, Field: "photos", Name: "cat.png", Size: int64(len(photo)), Type: "image/png"},
		{Ref: 2, Field: "docs", Name: "notes.txt", Size: int64(len(doc))},
	}})
	if r := uploadFile(t, conn, 1, photo, chunk, nil); !r.Done {
		t.Fatalf("photo reply %+v", r)
	}
	if r := uploadFile(t, conn, 2, doc, chunk, nil); !r.Done {
		t.Fatalf("doc reply %+v", r)
	}

	store.mu.Lock()
	creates := append([]UploadInfo(nil), store.creates...)
	store.mu.Unlock()
	want := []UploadInfo{
		{SocketID: "store-1", Field: "photos", Name: "cat.png", Size: int64(len(photo)), Type: "image/png"},
		{SocketID: "store-1", Field: "docs", Name: "notes.txt", Size: int64(len(doc)), Type: "text/plain; charset=utf-8"},
	}
	if fmt.Sprint(creates) != fmt.Sprint(want) {
		t.Fatalf("creates = %+v, want %+v", creates, want)
	}
	sock, err := us.e.GetSocket("store-1")
	if err != nil {
		t.Fatal(err)
	}
	if k := sock.Uploads()["photos"][0].Key(); !strings.HasPrefix(k, "mem/store-1/") {
		t.Fatalf("key = %q, want one from the store", k)
	}

	writeJSON(t, conn, Event{T: "save", ID: 1})
	readAck(t, conn, 1)
	us.mu.Lock()
	if len(us.errs) != 0 || !bytes.Equal(us.consumed["cat.png"], photo) || !bytes.Equal(us.consumed["notes.txt"], doc) {
		t.Errorf("consumed %d files with errors %v, want both files intact", len(us.consumed), us.errs)
	}
	us.mu.Unlock()
	if objects, _, _ := store.count(); objects != 0 {
		t.Errorf("store holds %d files after consume, want none", objects)
	}
	if n := us.stagingEntries(t); n != 0 {
		t.Errorf("local staging has %d files, want none with a custom store", n)
	}
}

func TestUploadStoreNeverSeesRefusedContent(t *testing.T) {
	store := newMemStore()
	us := newUploadServer(t, WithUploadStore(store))
	conn, data := connectPage(t, us.url, "?"+cookieSocketID+"=store-2", "")
	chunk := int(data.Uploads.Chunk)

	// Claims to be a PNG, but is text.
	fake := bytes.Repeat([]byte("not a png "), 2*chunk/10)
	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 1, Field: "photos", Name: "fake.png", Size: int64(len(fake)), Type: "image/png"},
	}})
	sendChunk(t, conn, 1, fake[:chunk])
	if r := readReplyFor(t, conn, 1); !strings.Contains(r.Error, ErrUploadNotAccepted.Error()) {
		t.Fatalf("reply %+v, want not accepted", r)
	}
	if _, creates, _ := store.count(); creates != 0 {
		t.Fatalf("store asked to create %d files for refused content, want none", creates)
	}

	// A store failure reaches the client as a generic error.
	store.mu.Lock()
	store.createErr = errors.New("bucket secret-bucket: permission denied")
	store.mu.Unlock()
	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 2, Field: "docs", Name: "a.txt", Size: 3},
	}})
	sendChunk(t, conn, 2, []byte("abc"))
	r := readReplyFor(t, conn, 2)
	if !strings.Contains(r.Error, ErrUploadFailed.Error()) || strings.Contains(r.Error, "secret") {
		t.Fatalf("reply %+v, want a generic upload failure", r)
	}
}

func TestUploadStoreBlockedWriteIsCancelled(t *testing.T) {
	store := newMemStore()
	store.blockWrites = true
	us := newUploadServer(t, WithUploadStore(store))
	conn, data := connectPage(t, us.url, "?"+cookieSocketID+"=store-3", "")
	chunk := int(data.Uploads.Chunk)

	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 1, Field: "docs", Name: "big.bin", Size: int64(2 * chunk)},
	}})
	sendChunk(t, conn, 1, bytes.Repeat([]byte{1}, chunk))
	select {
	case <-store.writing:
	case <-time.After(5 * time.Second):
		t.Fatal("store write never started")
	}

	// Clearing the uploads, as a handler might, must not wait for the store.
	sock, err := us.e.GetSocket("store-3")
	if err != nil {
		t.Fatal(err)
	}
	cleared := make(chan struct{})
	go func() {
		sock.ClearUploads()
		close(cleared)
	}()
	select {
	case <-cleared:
	case <-time.After(5 * time.Second):
		t.Fatal("ClearUploads blocked on a store write")
	}
	if r := readReplyFor(t, conn, 1); !strings.Contains(r.Error, ErrUploadCancelled.Error()) {
		t.Fatalf("reply %+v, want cancelled", r)
	}
	if _, _, aborts := store.count(); aborts != 1 {
		t.Fatalf("aborts = %d, want 1", aborts)
	}

	// A disconnect stops a blocked write too.
	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 2, Field: "docs", Name: "big.bin", Size: int64(2 * chunk)},
	}})
	sendChunk(t, conn, 2, bytes.Repeat([]byte{1}, chunk))
	select {
	case <-store.writing:
	case <-time.After(5 * time.Second):
		t.Fatal("store write never started")
	}
	conn.Close(websocket.StatusNormalClosure, "")
	deadline := time.Now().Add(disconnectDrainTimeout / 2)
	for {
		if _, _, aborts := store.count(); aborts == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("blocked write not aborted promptly after disconnect")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestConsumeUploadsKeep(t *testing.T) {
	ctx := t.Context()
	store := newMemStore()
	e := NewHttpHandler(ctx, staticHandler(), WithUploadStore(store))
	s := NewSocket(ctx, e, "keep")
	stage := func(name string) string {
		w, err := store.Create(ctx, UploadInfo{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(name)); err != nil {
			t.Fatal(err)
		}
		key, err := w.Commit(ctx)
		if err != nil {
			t.Fatal(err)
		}
		s.AssignUpload("docs", &Upload{Name: name, key: key, store: store})
		return key
	}
	kept, dropped := stage("kept"), stage("dropped")
	var keys []string
	errs := ConsumeUploads(s, "docs", func(u *Upload) error {
		keys = append(keys, u.Key())
		// File has no deadline, so a long copy is not cut short.
		f, err := u.File()
		if err != nil {
			return err
		}
		if b, err := io.ReadAll(f); err != nil || string(b) != u.Name {
			return fmt.Errorf("read %q, %v", b, err)
		}
		f.Close()
		// Open uses the caller's context.
		octx, cancel := context.WithCancel(ctx)
		defer cancel()
		f, err = u.Open(octx)
		if err != nil {
			return err
		}
		cancel()
		if _, err := f.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
			return fmt.Errorf("read after cancel: %v, want context.Canceled", err)
		}
		f.Close()
		if u.Name == "kept" {
			u.Keep()
		}
		return nil
	})
	if len(errs) != 0 || len(keys) != 2 {
		t.Fatalf("errs %v, keys %v", errs, keys)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	for i, d := range store.openDeadline {
		if d {
			t.Errorf("open %d had a deadline, want none", i)
		}
	}
	if _, ok := store.objects[kept]; !ok {
		t.Error("kept file was removed")
	}
	if _, ok := store.objects[dropped]; ok {
		t.Error("file not kept was left in the store")
	}
}

func TestDiskUploadStore(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "nested")
	store := DiskUploadStore{Dir: dir}
	w, err := store.Create(ctx, UploadInfo{Name: "photo.PNG"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"ab", "cd"} {
		if _, err := w.Write([]byte(p)); err != nil {
			t.Fatal(err)
		}
	}
	key, err := w.Commit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(key) != dir || !strings.HasPrefix(filepath.Base(key), "live-upload-") || !strings.HasSuffix(key, ".PNG") {
		t.Errorf("key = %q, want a live-upload-*.PNG file in %s", key, dir)
	}
	f, err := store.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(f)
	f.Close()
	if string(b) != "abcd" {
		t.Errorf("read %q, want abcd", b)
	}
	if err := store.Remove(ctx, key); err != nil {
		t.Fatal(err)
	}
	if err := store.Remove(ctx, key); err != nil {
		t.Errorf("removing a missing file: %v, want nil", err)
	}

	w, err = store.Create(ctx, UploadInfo{Name: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Abort(ctx); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("%d files left after abort, want none", len(entries))
	}
}
