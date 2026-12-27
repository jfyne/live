package live

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// pngData returns n bytes that sniff as image/png.
func pngData(n int) []byte {
	b := bytes.Repeat([]byte{0x42}, n)
	copy(b, "\x89PNG\r\n\x1a\n")
	return b
}

type uploadServer struct {
	e       *Engine
	url     string
	staging string

	// gate holds the "block" event's handler until it is closed.
	gate  chan struct{}
	saves atomic.Int32

	mu       sync.Mutex
	consumed map[string][]byte
	errs     []error
}

func newUploadServer(t *testing.T, configs ...EngineConfig) *uploadServer {
	t.Helper()
	us := &uploadServer{staging: t.TempDir(), consumed: map[string][]byte{}, gate: make(chan struct{})}
	h := staticHandler()
	h.MountHandler = func(_ context.Context, s *Socket) (any, error) {
		s.AllowUploads(&UploadConfig{
			Name:     "photos",
			MaxFiles: 2,
			MaxSize:  256 * 1024,
			Accept:   []string{"image/*"},
		})
		s.AllowUploads(&UploadConfig{Name: "docs"})
		s.AllowUploads(&UploadConfig{Name: "panicky", DetectContentType: func(head []byte) string {
			return string(head[:1])
		}})
		return nil, nil
	}
	h.HandleEvent("validate", func(_ context.Context, s *Socket, p Params) (any, error) {
		ValidateUploads(s, p)
		return nil, nil
	})
	h.HandleEvent("block", func(ctx context.Context, _ *Socket, _ Params) (any, error) {
		select {
		case <-us.gate:
		case <-ctx.Done():
		}
		return nil, nil
	})
	h.HandleEvent("save", func(_ context.Context, s *Socket, _ Params) (any, error) {
		us.saves.Add(1)
		for _, field := range []string{"photos", "docs"} {
			errs := ConsumeUploads(s, field, func(u *Upload) error {
				f, err := u.File()
				if err != nil {
					return err
				}
				defer f.Close()
				b, err := io.ReadAll(f)
				if err != nil {
					return err
				}
				us.mu.Lock()
				us.consumed[u.Name] = b
				us.mu.Unlock()
				return nil
			})
			us.mu.Lock()
			us.errs = append(us.errs, errs...)
			us.mu.Unlock()
		}
		return nil, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	us.e = NewHttpHandler(ctx, h, append([]EngineConfig{WithUploadStagingLocation(us.staging)}, configs...)...)
	server := httptest.NewServer(us.e)
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
		cancel()
	})
	us.url = server.URL
	return us
}

// stagingEntries counts the files left in the staging location.
func (us *uploadServer) stagingEntries(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir(us.staging)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

// waitStagingEmpty waits for every staged file to be removed.
func (us *uploadServer) waitStagingEmpty(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for us.stagingEntries(t) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("staging location still has %d entries", us.stagingEntries(t))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func writeJSON(t *testing.T, conn *websocket.Conn, ev Event) {
	t.Helper()
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(t.Context(), websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
}

func sendUploadControl(t *testing.T, conn *websocket.Conn, c uploadControl) {
	t.Helper()
	d, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	writeJSON(t, conn, Event{T: eventUpload, Data: d})
}

func sendChunk(t *testing.T, conn *websocket.Conn, ref uint32, data []byte) {
	t.Helper()
	frame := make([]byte, uploadRefLen+len(data))
	binary.BigEndian.PutUint32(frame, ref)
	copy(frame[uploadRefLen:], data)
	if err := conn.Write(t.Context(), websocket.MessageBinary, frame); err != nil {
		t.Fatal(err)
	}
}

// readReply reads events until an upload reply, counting the patches it skips.
func readReply(t *testing.T, conn *websocket.Conn, patches *int) uploadReply {
	t.Helper()
	for {
		ev := readEvent(t, conn)
		switch ev.T {
		case eventUpload:
			var r uploadReply
			if err := json.Unmarshal(ev.Data, &r); err != nil {
				t.Fatal(err)
			}
			return r
		case EventPatch:
			if patches != nil {
				*patches++
			}
		case EventError:
			t.Fatalf("unexpected error event: %s", ev.Data)
		}
	}
}

// readAck reads events until the ack of the event with id.
func readAck(t *testing.T, conn *websocket.Conn, id int) {
	t.Helper()
	for {
		ev := readEvent(t, conn)
		if ev.T == EventAck && ev.ID == id {
			return
		}
		if ev.T == EventError {
			t.Fatalf("unexpected error event: %s", ev.Data)
		}
	}
}

// uploadFile sends data as ref in chunks, waiting for each ack, and returns
// the final reply.
func uploadFile(t *testing.T, conn *websocket.Conn, ref uint32, data []byte, chunk int, patches *int) uploadReply {
	t.Helper()
	var last uploadReply
	prev := int64(-1)
	for off := 0; off < len(data); off += chunk {
		end := min(off+chunk, len(data))
		sendChunk(t, conn, ref, data[off:end])
		last = readReply(t, conn, patches)
		if last.Ref != ref {
			t.Fatalf("reply for ref %d, want %d", last.Ref, ref)
		}
		if last.Error != "" {
			return last
		}
		// Acks count every byte received for the file so far.
		if prev >= 0 && last.Bytes-prev != int64(end-off) {
			t.Fatalf("ack bytes = %d after %d, want %d more", last.Bytes, prev, end-off)
		}
		prev = last.Bytes
	}
	return last
}

func TestWebsocketUploadEndToEnd(t *testing.T) {
	us := newUploadServer(t)
	conn, data := connectPage(t, us.url, "?"+cookieSocketID+"=up-1", "")
	if data.Uploads == nil || data.Uploads.Chunk != 32768-uploadRefLen {
		t.Fatalf("connect uploads = %+v, want chunk %d", data.Uploads, 32768-uploadRefLen)
	}
	chunk := int(data.Uploads.Chunk)

	photo := pngData(200 * 1024)
	doc := []byte("hello, world")
	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 1, Field: "photos", Name: "C:\\fakepath\\cat.png", Size: int64(len(photo)), Type: "image/png"},
		{Ref: 2, Field: "docs", Name: "notes.txt", Size: int64(len(doc))},
		{Ref: 3, Field: "docs", Name: "empty.txt", Size: 0},
	}})
	// The empty file is complete as soon as it starts.
	if r := readReply(t, conn, nil); r.Ref != 3 || !r.Done {
		t.Fatalf("empty file reply = %+v, want done", r)
	}

	sock, err := us.e.GetSocket("up-1")
	if err != nil {
		t.Fatal(err)
	}
	patches := 0
	rendersBefore := sock.renders.Load()
	if r := uploadFile(t, conn, 1, photo, chunk, &patches); !r.Done || r.Bytes != int64(len(photo)) {
		t.Fatalf("photo reply = %+v, want done", r)
	}
	// Progress renders are throttled, not one per chunk.
	if chunks, renders := (len(photo)+chunk-1)/chunk, sock.renders.Load()-rendersBefore; renders >= uint64(chunks) {
		t.Errorf("%d renders for %d chunks, want fewer", renders, chunks)
	}
	if r := uploadFile(t, conn, 2, doc, chunk, &patches); !r.Done {
		t.Fatalf("doc reply = %+v, want done", r)
	}

	ups := sock.Uploads()
	if got := ups["photos"]; len(got) != 1 || got[0].Name != "cat.png" || got[0].Type != "image/png" || got[0].Progress != 1 {
		t.Fatalf("photos entry = %+v", got)
	}
	if ups.HasErrors() {
		t.Fatalf("unexpected errors: %+v", ups)
	}

	writeJSON(t, conn, Event{T: "save", ID: 1})
	readAck(t, conn, 1)

	us.mu.Lock()
	defer us.mu.Unlock()
	if len(us.errs) != 0 {
		t.Fatalf("consume errors: %v", us.errs)
	}
	if !bytes.Equal(us.consumed["cat.png"], photo) || !bytes.Equal(us.consumed["notes.txt"], doc) {
		t.Fatalf("consumed content does not match what was sent")
	}
	if b, ok := us.consumed["empty.txt"]; !ok || len(b) != 0 {
		t.Fatalf("empty file not consumed: %v %v", b, ok)
	}
	if n := us.stagingEntries(t); n != 0 {
		t.Fatalf("staging has %d files after consume, want none", n)
	}
}

func TestWebsocketUploadRefusals(t *testing.T) {
	us := newUploadServer(t, WithMaxUploadSize(512*1024))
	conn, data := connectPage(t, us.url, "?"+cookieSocketID+"=up-2", "")
	chunk := int(data.Uploads.Chunk)

	t.Run("refused at start", func(t *testing.T) {
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 10, Field: "photos", Name: "big.png", Size: 300 * 1024, Type: "image/png"},
			{Ref: 11, Field: "photos", Name: "doc.pdf", Size: 10, Type: "application/pdf"},
			{Ref: 12, Field: "nope", Name: "x.txt", Size: 1},
			{Ref: 0, Field: "docs", Name: "noref.txt", Size: 1},
		}})
		want := map[uint32]error{10: ErrUploadTooLarge, 11: ErrUploadNotAccepted, 12: ErrUploadNotFound, 0: ErrUploadMalformed}
		for range want {
			r := readReply(t, conn, nil)
			wantErr, ok := want[r.Ref]
			if !ok || !strings.Contains(r.Error, wantErr.Error()) {
				t.Fatalf("reply %+v, want error %v", r, wantErr)
			}
		}
	})

	t.Run("too many files", func(t *testing.T) {
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 20, Field: "photos", Name: "a.png", Size: 10},
			{Ref: 21, Field: "photos", Name: "b.png", Size: 10},
			{Ref: 22, Field: "photos", Name: "c.png", Size: 10},
		}})
		for range 3 {
			if r := readReply(t, conn, nil); !strings.Contains(r.Error, ErrUploadTooManyFiles.Error()) {
				t.Fatalf("reply %+v, want too many files", r)
			}
		}
	})

	t.Run("total over MaxUploadSize", func(t *testing.T) {
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 30, Field: "docs", Name: "a.bin", Size: 300 * 1024},
			{Ref: 31, Field: "docs", Name: "b.bin", Size: 300 * 1024},
		}})
		for range 2 {
			if r := readReply(t, conn, nil); !strings.Contains(r.Error, ErrUploadTooLarge.Error()) {
				t.Fatalf("reply %+v, want too large", r)
			}
		}
	})

	t.Run("content does not match accept", func(t *testing.T) {
		content := bytes.Repeat([]byte("not an image "), 100)
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 40, Field: "photos", Name: "fake.png", Size: int64(len(content)), Type: "image/png"},
		}})
		r := uploadFile(t, conn, 40, content, chunk, nil)
		if !strings.Contains(r.Error, ErrUploadNotAccepted.Error()) {
			t.Fatalf("reply %+v, want not accepted", r)
		}
		// Later chunks for the failed file are dropped.
		sendChunk(t, conn, 40, []byte("more"))
		writeJSON(t, conn, Event{T: "noop-event", ID: 2})
		readAck(t, conn, 2)
	})

	t.Run("more bytes than declared", func(t *testing.T) {
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 50, Field: "docs", Name: "liar.txt", Size: 4},
		}})
		sendChunk(t, conn, 50, []byte("12345678"))
		if r := readReply(t, conn, nil); !strings.Contains(r.Error, ErrUploadTooLarge.Error()) {
			t.Fatalf("reply %+v, want too large", r)
		}
	})

	t.Run("unknown ref and short frames are dropped", func(t *testing.T) {
		sendChunk(t, conn, 999, []byte("hi"))
		if err := conn.Write(t.Context(), websocket.MessageBinary, []byte{1, 2}); err != nil {
			t.Fatal(err)
		}
		writeJSON(t, conn, Event{T: "noop-event", ID: 3})
		readAck(t, conn, 3)
	})

	t.Run("malformed control is an event error", func(t *testing.T) {
		writeJSON(t, conn, Event{T: eventUpload, Data: json.RawMessage(`{"op":"explode"}`)})
		for {
			ev := readEvent(t, conn)
			if ev.T == EventError {
				if !strings.Contains(string(ev.Data), ErrUploadMalformed.Error()) {
					t.Fatalf("error event %s", ev.Data)
				}
				break
			}
		}
		writeJSON(t, conn, Event{T: "noop-event", ID: 4})
		readAck(t, conn, 4)
	})

	sock, err := us.e.GetSocket("up-2")
	if err != nil {
		t.Fatal(err)
	}
	// Nothing refused or failed is left staged.
	for _, list := range sock.Uploads() {
		for _, u := range list {
			if u.Key() != "" {
				t.Errorf("entry %q still has a staged file", u.Name)
			}
		}
	}
	if n := us.stagingEntries(t); n != 0 {
		t.Errorf("staging has %d files, want none", n)
	}
}

func TestWebsocketUploadCancelAndValidate(t *testing.T) {
	us := newUploadServer(t)
	conn, data := connectPage(t, us.url, "?"+cookieSocketID+"=up-3", "")
	chunk := int(data.Uploads.Chunk)
	photo := pngData(3 * chunk)

	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 1, Field: "photos", Name: "a.png", Size: int64(len(photo)), Type: "image/png"},
		{Ref: 2, Field: "photos", Name: "b.png", Size: int64(len(photo)), Type: "image/png"},
	}})
	sendChunk(t, conn, 1, photo[:chunk])
	if r := readReply(t, conn, nil); r.Bytes != int64(chunk) {
		t.Fatalf("reply %+v", r)
	}
	sendChunk(t, conn, 2, photo[:chunk])
	readReply(t, conn, nil)

	// A validation that still lists a.png keeps its upload going, and drops b.png.
	writeJSON(t, conn, Event{T: "validate", ID: 1, Data: json.RawMessage(`{"uploads":{"photos":[{"name":"a.png","size":` +
		jsonInt(len(photo)) + `,"type":"image/png"}]}}`)})
	// The client is told that b.png was dropped, so it stops waiting for it.
	cancelled := false
	for acked := false; !acked || !cancelled; {
		ev := readEvent(t, conn)
		switch {
		case ev.T == EventAck && ev.ID == 1:
			acked = true
		case ev.T == eventUpload:
			var r uploadReply
			if err := json.Unmarshal(ev.Data, &r); err != nil {
				t.Fatal(err)
			}
			if r.Ref != 2 || !strings.Contains(r.Error, ErrUploadCancelled.Error()) {
				t.Fatalf("reply %+v, want b.png cancelled", r)
			}
			cancelled = true
		}
	}

	sock, err := us.e.GetSocket("up-3")
	if err != nil {
		t.Fatal(err)
	}
	if got := sock.Uploads()["photos"]; len(got) != 1 || got[0].Name != "a.png" || got[0].Progress == 0 {
		t.Fatalf("after validate photos = %+v, want a.png in progress", got)
	}

	// b.png is gone: its chunks are dropped and answered with an error.
	sendChunk(t, conn, 2, photo[chunk:2*chunk])
	if r := readReply(t, conn, nil); r.Ref != 2 || !strings.Contains(r.Error, ErrUploadCancelled.Error()) {
		t.Fatalf("reply %+v, want b.png cancelled", r)
	}
	if r := uploadFile(t, conn, 1, photo[chunk:], chunk, nil); r.Ref != 1 || !r.Done {
		t.Fatalf("reply %+v, want a.png done", r)
	}

	// Cancel a new upload part way through.
	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 3, Field: "docs", Name: "c.txt", Size: 100},
	}})
	sendChunk(t, conn, 3, []byte("partial"))
	readReply(t, conn, nil)
	sendUploadControl(t, conn, uploadControl{Op: "cancel", Refs: []uint32{3}})
	writeJSON(t, conn, Event{T: "noop-event", ID: 2})
	readAck(t, conn, 2)
	if got := sock.Uploads()["docs"]; len(got) != 0 {
		t.Fatalf("docs after cancel = %+v, want none", got)
	}

	writeJSON(t, conn, Event{T: "save", ID: 3})
	readAck(t, conn, 3)
	us.mu.Lock()
	if !bytes.Equal(us.consumed["a.png"], photo) || len(us.consumed) != 1 {
		t.Errorf("consumed %d files, want a.png only", len(us.consumed))
	}
	us.mu.Unlock()
	if n := us.stagingEntries(t); n != 0 {
		t.Errorf("staging has %d files after consume, want none", n)
	}
}

func jsonInt(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestWebsocketUploadDisconnectRemovesFiles(t *testing.T) {
	us := newUploadServer(t)
	conn, data := connectPage(t, us.url, "?"+cookieSocketID+"=up-4", "")
	chunk := int(data.Uploads.Chunk)
	photo := pngData(4 * chunk)

	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 1, Field: "photos", Name: "done.png", Size: int64(chunk), Type: "image/png"},
		{Ref: 2, Field: "photos", Name: "partial.png", Size: int64(len(photo)), Type: "image/png"},
	}})
	if r := uploadFile(t, conn, 1, photo[:chunk], chunk, nil); !r.Done {
		t.Fatalf("reply %+v", r)
	}
	sendChunk(t, conn, 2, photo[:chunk])
	readReply(t, conn, nil)
	if us.stagingEntries(t) == 0 {
		t.Fatal("nothing staged before disconnect")
	}

	conn.Close(websocket.StatusNormalClosure, "")
	us.waitStagingEmpty(t)
}

func TestWebsocketUploadFrameOverReadLimit(t *testing.T) {
	us := newUploadServer(t, WithWebsocketMaxMessageSize(1024))
	conn, data := connectPage(t, us.url, "?"+cookieSocketID+"=up-5", "")
	if data.Uploads == nil || data.Uploads.Chunk != 1024-uploadRefLen {
		t.Fatalf("connect uploads = %+v, want chunk %d", data.Uploads, 1024-uploadRefLen)
	}
	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 1, Field: "docs", Name: "a.bin", Size: 4096},
	}})
	sendChunk(t, conn, 1, make([]byte, 2048))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for {
		_, _, err := conn.Read(ctx)
		if err != nil {
			if code := websocket.CloseStatus(err); code != websocket.StatusMessageTooBig {
				t.Fatalf("close status = %d (%v), want %d", code, err, websocket.StatusMessageTooBig)
			}
			break
		}
	}
	us.waitStagingEmpty(t)
}

func TestUploadChunkSize(t *testing.T) {
	for _, tt := range []struct {
		limit, want int64
	}{
		{-1, maxUploadChunk},
		{32768, 32768 - uploadRefLen},
		{1 << 20, maxUploadChunk},
		{uploadRefLen, 0},
		{0, 0},
	} {
		e := &Engine{MaxMessageSize: tt.limit}
		if got := e.uploadChunkSize(); got != tt.want {
			t.Errorf("limit %d: chunk = %d, want %d", tt.limit, got, tt.want)
		}
	}
}

func TestWebsocketUploadRaceWithRenders(t *testing.T) {
	us := newUploadServer(t, WithMaxUploadSize(8<<20))
	conn, data := connectPage(t, us.url, "?"+cookieSocketID+"=up-6", "")
	chunk := int(data.Uploads.Chunk)
	sock, err := us.e.GetSocket("up-6")
	if err != nil {
		t.Fatal(err)
	}

	content := bytes.Repeat([]byte("0123456789abcdef"), (2<<20)/16)
	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 1, Field: "docs", Name: "big.bin", Size: int64(len(content))},
	}})

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = sock.Render(context.Background())
			_ = sock.Uploads()
			ValidateUploads(sock, Params{upKey: map[string]any{"docs": []any{
				map[string]any{"name": "big.bin", "size": int64(len(content))},
			}}})
		}
	})
	patches := 0
	r := uploadFile(t, conn, 1, content, chunk, &patches)
	close(stop)
	wg.Wait()
	if !r.Done {
		t.Fatalf("reply %+v, want done", r)
	}
	chunks := (len(content) + chunk - 1) / chunk
	t.Logf("%d chunks, %d patches", chunks, patches)

	writeJSON(t, conn, Event{T: "save", ID: 1})
	readAck(t, conn, 1)
	us.mu.Lock()
	defer us.mu.Unlock()
	if !bytes.Equal(us.consumed["big.bin"], content) {
		t.Fatal("consumed content does not match")
	}
}

func TestAcceptsType(t *testing.T) {
	for _, tt := range []struct {
		accept []string
		typ    string
		want   bool
	}{
		{nil, "anything/at-all", true},
		{[]string{"image/png"}, "image/png", true},
		{[]string{"image/png"}, "IMAGE/PNG", true},
		{[]string{"image/*"}, "image/webp", true},
		{[]string{"image/*"}, "imagex/webp", false},
		{[]string{"*/*"}, "application/zip", true},
		{[]string{"text/plain"}, "text/plain; charset=utf-8", true},
		{[]string{"text/plain; charset=utf-8"}, "text/plain", true},
		{[]string{"image/png"}, "", false},
		{[]string{"image/png", "application/pdf"}, "application/pdf", true},
	} {
		if got := acceptsType(tt.accept, tt.typ); got != tt.want {
			t.Errorf("acceptsType(%q, %q) = %v, want %v", tt.accept, tt.typ, got, tt.want)
		}
	}
}

func TestCleanUploadName(t *testing.T) {
	for in, want := range map[string]string{
		"photo.png":                   "photo.png",
		"C:\\fakepath\\photo.png":     "photo.png",
		"../../etc/passwd":            "passwd",
		"..":                          "",
		"a\x00b\nc.txt":               "abc.txt",
		"/":                           "",
		"dir/":                        "dir",
		"résumé final.pdf":            "résumé final.pdf",
		"x.png\u202egnp.exe":          "x.pnggnp.exe",
		strings.Repeat("a", 10) + "/": strings.Repeat("a", 10),
	} {
		if got := cleanUploadName(in); got != want {
			t.Errorf("cleanUploadName(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"a.png":               ".png",
		"a.tar.gz":            ".gz",
		"a":                   "",
		"a.":                  "",
		"a.p/ng":              "",
		"a.verylongextension": "",
		"a.p ng":              "",
	} {
		if got := stagingExt(in); got != want {
			t.Errorf("stagingExt(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDeleteSocketRemovesStagedUploads(t *testing.T) {
	staging := t.TempDir()
	ctx := t.Context()
	e := NewHttpHandler(ctx, staticHandler(), WithUploadStagingLocation(staging))
	sock := NewSocket(ctx, e, "del")
	e.AddSocket(sock)
	store := e.uploadStore()
	w, err := store.Create(ctx, UploadInfo{Name: "x.txt"})
	if err != nil {
		t.Fatal(err)
	}
	key, err := w.Commit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sock.AssignUpload("x", &Upload{Name: "x", key: key, store: store})
	e.DeleteSocket(sock)
	if _, err := os.Stat(key); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged file still exists: %v", err)
	}
	if err := sock.beginUpload(ctx, &UploadConfig{Name: "x"}, &Upload{Name: "y"}, 1); !errors.Is(err, ErrNoSocket) {
		t.Fatalf("upload after delete: %v, want ErrNoSocket", err)
	}
}

// readReplyFor reads upload replies until one for ref.
func readReplyFor(t *testing.T, conn *websocket.Conn, ref uint32) uploadReply {
	t.Helper()
	for {
		if r := readReply(t, conn, nil); r.Ref == ref {
			return r
		}
	}
}

func TestWebsocketUploadReviewRegressions(t *testing.T) {
	us := newUploadServer(t, WithMaxUploadSize(512*1024))
	conn, data := connectPage(t, us.url, "?"+cookieSocketID+"=up-reg", "")
	chunk := int(data.Uploads.Chunk)
	sock, err := us.e.GetSocket("up-reg")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("huge sizes do not overflow MaxUploadSize", func(t *testing.T) {
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 1, Field: "docs", Name: "a", Size: 1 << 62},
			{Ref: 2, Field: "docs", Name: "b", Size: 1 << 62},
			{Ref: 3, Field: "docs", Name: "c", Size: math.MaxInt64},
		}})
		for range 3 {
			if r := readReply(t, conn, nil); !strings.Contains(r.Error, ErrUploadTooLarge.Error()) {
				t.Fatalf("reply %+v, want too large", r)
			}
		}
	})

	t.Run("accepted files hold no staged file before their content", func(t *testing.T) {
		var files []uploadStartFile
		for i := range 100 {
			files = append(files, uploadStartFile{Ref: uint32(100 + i), Field: "docs", Name: "f", Size: 10})
		}
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: files})
		writeJSON(t, conn, Event{T: "noop-event", ID: 1})
		readAck(t, conn, 1)
		if n := us.stagingEntries(t); n != 0 {
			t.Fatalf("staging has %d files before any content, want none", n)
		}
		refs := make([]uint32, 0, len(files))
		for _, f := range files {
			refs = append(refs, f.Ref)
		}
		sendUploadControl(t, conn, uploadControl{Op: "cancel", Refs: refs})
	})

	t.Run("a panicking DetectContentType fails the file, not the server", func(t *testing.T) {
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 200, Field: "panicky", Name: "empty.bin", Size: 0},
		}})
		if r := readReplyFor(t, conn, 200); !strings.Contains(r.Error, ErrUploadFailed.Error()) {
			t.Fatalf("reply %+v, want upload failed", r)
		}
		writeJSON(t, conn, Event{T: "noop-event", ID: 2})
		readAck(t, conn, 2)
	})

	t.Run("unknown refs and fields are answered with errors", func(t *testing.T) {
		sendChunk(t, conn, 999, []byte("hi"))
		if r := readReplyFor(t, conn, 999); !strings.Contains(r.Error, ErrUploadCancelled.Error()) {
			t.Fatalf("reply %+v, want cancelled", r)
		}
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 400, Field: "avatar", Name: "me.png", Size: 3},
		}})
		if r := readReplyFor(t, conn, 400); !strings.Contains(r.Error, ErrUploadNotFound.Error()) {
			t.Fatalf("reply %+v, want not found", r)
		}
		// Refusals for unknown fields keep no state, however many arrive.
		for i := range 8 {
			ref := uint32(410 + i)
			sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
				{Ref: ref, Field: fmt.Sprintf("unknown-%d", i), Name: "x", Size: 3},
			}})
			if r := readReplyFor(t, conn, ref); !strings.Contains(r.Error, ErrUploadNotFound.Error()) {
				t.Fatalf("reply %+v, want not found", r)
			}
		}
		for field := range sock.Uploads() {
			if field == "avatar" || strings.HasPrefix(field, "unknown-") {
				t.Fatalf("uploads kept unknown field %q", field)
			}
		}
	})

	t.Run("cancel removes files that are already complete", func(t *testing.T) {
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 500, Field: "docs", Name: "one.txt", Size: 3},
			{Ref: 501, Field: "docs", Name: "two.txt", Size: 3},
		}})
		if r := uploadFile(t, conn, 500, []byte("one"), chunk, nil); !r.Done {
			t.Fatalf("reply %+v", r)
		}
		sendUploadControl(t, conn, uploadControl{Op: "cancel", Refs: []uint32{500, 501}})
		writeJSON(t, conn, Event{T: "noop-event", ID: 3})
		readAck(t, conn, 3)
		if got := sock.Uploads()["docs"]; len(got) != 0 {
			t.Fatalf("docs after cancel = %+v, want none", got)
		}
		if n := us.stagingEntries(t); n != 0 {
			t.Fatalf("staging has %d files after cancel, want none", n)
		}
	})

	t.Run("files of the same name and size each keep their upload", func(t *testing.T) {
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 600, Field: "docs", Name: "same.txt", Size: 4},
			{Ref: 601, Field: "docs", Name: "same.txt", Size: 4},
		}})
		sendChunk(t, conn, 600, []byte("ab"))
		readReplyFor(t, conn, 600)
		same := `{"name":"same.txt","size":4}`
		writeJSON(t, conn, Event{T: "validate", ID: 4, Data: json.RawMessage(`{"uploads":{"photos":[],"panicky":[],"docs":[` + same + `,` + same + `]}}`)})
		readAck(t, conn, 4)
		if r := uploadFile(t, conn, 600, []byte("cd"), chunk, nil); !r.Done {
			t.Fatalf("reply %+v", r)
		}
		if r := uploadFile(t, conn, 601, []byte("efgh"), chunk, nil); !r.Done {
			t.Fatalf("reply %+v", r)
		}
		writeJSON(t, conn, Event{T: "save", ID: 5})
		readAck(t, conn, 5)
		us.mu.Lock()
		errs := us.errs
		us.mu.Unlock()
		if len(errs) != 0 {
			t.Fatalf("consume errors: %v", errs)
		}
		if n := us.stagingEntries(t); n != 0 {
			t.Fatalf("staging has %d files after consume, want none", n)
		}
	})

	t.Run("assigning a copy of an entry keeps its file", func(t *testing.T) {
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 700, Field: "docs", Name: "keep.txt", Size: 4},
			{Ref: 701, Field: "docs", Name: "going.txt", Size: 4},
		}})
		if r := uploadFile(t, conn, 700, []byte("keep"), chunk, nil); !r.Done {
			t.Fatalf("reply %+v", r)
		}
		sendChunk(t, conn, 701, []byte("go"))
		readReplyFor(t, conn, 701)
		for _, u := range sock.Uploads()["docs"] {
			sock.AssignUpload("docs", u)
		}
		if r := uploadFile(t, conn, 701, []byte("ne"), chunk, nil); !r.Done {
			t.Fatalf("in-flight copy reply %+v, want done", r)
		}
		for _, u := range sock.Uploads()["docs"] {
			f, err := u.File()
			if err != nil {
				t.Fatalf("%s: %v", u.Name, err)
			}
			f.Close()
		}
		sock.ClearUploads()
	})
}

func TestOtherMethodsStillRender(t *testing.T) {
	_, url := newIDTestServer(t, staticHandler())
	req, _ := http.NewRequest(http.MethodOptions, url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("OPTIONS status = %d, want 200", resp.StatusCode)
	}
}

func TestWebsocketUploadChunkOverAdvertised(t *testing.T) {
	us := newUploadServer(t, WithWebsocketMaxMessageSize(-1))
	conn, data := connectPage(t, us.url, "?"+cookieSocketID+"=up-chunk", "")
	chunk := int(data.Uploads.Chunk)
	if chunk != maxUploadChunk {
		t.Fatalf("chunk = %d, want %d", chunk, maxUploadChunk)
	}
	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 1, Field: "docs", Name: "big.bin", Size: int64(4 * chunk)},
	}})
	sendChunk(t, conn, 1, make([]byte, chunk+1))
	if r := readReplyFor(t, conn, 1); !strings.Contains(r.Error, ErrUploadMalformed.Error()) {
		t.Fatalf("reply %+v, want malformed", r)
	}
}
