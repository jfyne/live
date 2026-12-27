package live

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Regression tests for the review of the websocket upload protocol.

// writeRaw sends a text message as is.
func writeRaw(t *testing.T, conn *websocket.Conn, msg string) {
	t.Helper()
	if err := conn.Write(t.Context(), websocket.MessageText, []byte(msg)); err != nil {
		t.Fatal(err)
	}
}

// readSubmitRefusal reads events until the refusal of the submit with id,
// failing on its ack.
func readSubmitRefusal(t *testing.T, conn *websocket.Conn, id int) uploadReply {
	t.Helper()
	for {
		ev := readEvent(t, conn)
		switch {
		case ev.T == eventUpload:
			var r uploadReply
			if err := json.Unmarshal(ev.Data, &r); err != nil {
				t.Fatal(err)
			}
			if r.Submit == id {
				return r
			}
		case ev.T == EventAck && ev.ID == id:
			t.Fatalf("submit %d acked without a refusal", id)
		case ev.T == EventError:
			t.Fatalf("unexpected error event: %s", ev.Data)
		}
	}
}

// readCancelled reads the cancellation notices for refs, whose entries a
// start, validation or clear dropped.
func readCancelled(t *testing.T, conn *websocket.Conn, refs ...uint32) {
	t.Helper()
	for _, ref := range refs {
		if r := readReplyFor(t, conn, ref); !strings.Contains(r.Error, ErrUploadCancelled.Error()) {
			t.Fatalf("reply %+v, want ref %d cancelled", r, ref)
		}
	}
}

func TestUploadSubmitRefusedWhenFilesDropped(t *testing.T) {
	us := newUploadServer(t)
	conn, data := connectPage(t, us.url, "?"+cookieSocketID+"=submit-1", "")
	chunk := int(data.Uploads.Chunk)
	validate := func(id int, docs string) {
		writeRaw(t, conn, `{"t":"validate","i":`+jsonInt(id)+`,"d":{"uploads":{"photos":[],"panicky":[],"docs":[`+docs+`]}}}`)
	}

	t.Run("a complete file dropped by a validation is reported", func(t *testing.T) {
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 1, Field: "docs", Name: "a.txt", Size: 3},
			{Ref: 2, Field: "docs", Name: "b.txt", Size: 3},
		}})
		if r := uploadFile(t, conn, 1, []byte("aaa"), chunk, nil); !r.Done {
			t.Fatalf("reply %+v", r)
		}
		validate(1, `{"name":"b.txt","size":3}`)
		if r := readReplyFor(t, conn, 1); !strings.Contains(r.Error, ErrUploadCancelled.Error()) {
			t.Fatalf("reply %+v, want a.txt cancelled", r)
		}
		readAck(t, conn, 1)
		if r := uploadFile(t, conn, 2, []byte("bbb"), chunk, nil); !r.Done {
			t.Fatalf("reply %+v", r)
		}
		writeRaw(t, conn, `{"t":"save","i":2,"u":[1,2]}`)
		if r := readSubmitRefusal(t, conn, 2); !strings.Contains(r.Error, ErrUploadCancelled.Error()) {
			t.Fatalf("refusal %+v, want cancelled", r)
		}
		readAck(t, conn, 2)
		if n := us.saves.Load(); n != 0 {
			t.Fatalf("save ran %d times, want 0", n)
		}
	})

	t.Run("a validation after the last frame refuses the submit", func(t *testing.T) {
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 3, Field: "docs", Name: "c.txt", Size: 3},
		}})
		sendChunk(t, conn, 3, []byte("ccc"))
		// The client clears the selection before it sees done.
		validate(3, ``)
		if r := readReplyFor(t, conn, 3); !r.Done {
			t.Fatalf("reply %+v, want done first", r)
		}
		readAck(t, conn, 3)
		writeRaw(t, conn, `{"t":"save","i":4,"u":[3]}`)
		readSubmitRefusal(t, conn, 4)
		readAck(t, conn, 4)
		if n := us.saves.Load(); n != 0 {
			t.Fatalf("save ran %d times, want 0", n)
		}
	})

	t.Run("another form's start for the field refuses the first submit", func(t *testing.T) {
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 5, Field: "docs", Name: "first.txt", Size: 3},
		}})
		if r := uploadFile(t, conn, 5, []byte("one"), chunk, nil); !r.Done {
			t.Fatalf("reply %+v", r)
		}
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 6, Field: "docs", Name: "second.txt", Size: 3},
		}})
		writeRaw(t, conn, `{"t":"save","i":5,"u":[5]}`)
		readSubmitRefusal(t, conn, 5)
		readAck(t, conn, 5)
		writeRaw(t, conn, `{"t":"save","i":6,"u":[6]}`)
		if r := readSubmitRefusal(t, conn, 6); !strings.Contains(r.Error, ErrUploadIncomplete.Error()) {
			t.Fatalf("refusal %+v, want incomplete", r)
		}
		readAck(t, conn, 6)
		if n := us.saves.Load(); n != 0 {
			t.Fatalf("save ran %d times, want 0", n)
		}
	})

	t.Run("a refused submit drops the rest of its batch", func(t *testing.T) {
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 10, Field: "docs", Name: "a.txt", Size: 1},
			{Ref: 11, Field: "docs", Name: "b.txt", Size: 1},
		}})
		sendChunk(t, conn, 10, []byte("a"))
		sendChunk(t, conn, 11, []byte("b"))
		// Sent after the last frame, before the client sees done.
		validate(10, `{"name":"b.txt","size":1}`)
		readReplyFor(t, conn, 10)
		readReplyFor(t, conn, 11)
		readAck(t, conn, 10)
		sock, err := us.e.GetSocket("submit-1")
		if err != nil {
			t.Fatal(err)
		}
		renders := sock.renders.Load()
		writeRaw(t, conn, `{"t":"save","i":11,"u":[10,11]}`)
		readSubmitRefusal(t, conn, 11)
		readAck(t, conn, 11)
		if sock.renders.Load() == renders {
			t.Error("a refused submit did not render the batch it dropped")
		}
		if docs := sock.Uploads()["docs"]; len(docs) != 0 {
			t.Errorf("docs %+v, want the refused batch dropped", docs)
		}
		// A later submit without files finds nothing of the failed batch.
		writeRaw(t, conn, `{"t":"save","i":12}`)
		readAck(t, conn, 12)
		us.mu.Lock()
		_, leaked := us.consumed["b.txt"]
		us.mu.Unlock()
		if leaked {
			t.Fatal("a later submit consumed b.txt from the refused batch")
		}
	})

	t.Run("a submit with every file staged runs", func(t *testing.T) {
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 7, Field: "docs", Name: "ok.txt", Size: 2},
		}})
		if r := uploadFile(t, conn, 7, []byte("ok"), chunk, nil); !r.Done {
			t.Fatalf("reply %+v", r)
		}
		writeRaw(t, conn, `{"t":"save","i":7,"u":[7]}`)
		readAck(t, conn, 7)
		us.mu.Lock()
		defer us.mu.Unlock()
		if us.saves.Load() != 2 || string(us.consumed["ok.txt"]) != "ok" {
			t.Fatalf("saves %d, consumed %q", us.saves.Load(), us.consumed["ok.txt"])
		}
	})
}

func TestUploadClientCancelInterruptsStoreWrite(t *testing.T) {
	store := newMemStore()
	store.blockWrites = true
	us := newUploadServer(t, WithUploadStore(store))
	conn, data := connectPage(t, us.url, "?"+cookieSocketID+"=cancel-1", "")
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
	sendUploadControl(t, conn, uploadControl{Op: "cancel", Refs: []uint32{1}})
	if r := readReplyFor(t, conn, 1); !strings.Contains(r.Error, ErrUploadCancelled.Error()) {
		t.Fatalf("reply %+v, want cancelled", r)
	}
	writeJSON(t, conn, Event{T: "noop-event", ID: 1})
	readAck(t, conn, 1)
	if _, _, aborts := store.count(); aborts != 1 {
		t.Fatalf("aborts = %d, want 1", aborts)
	}
	sock, err := us.e.GetSocket("cancel-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := sock.Uploads()["docs"]; len(got) != 0 {
		t.Fatalf("docs after cancel = %+v, want none", got)
	}
}

func TestUploadCancelQueuedBeforeWriterStarts(t *testing.T) {
	store := newMemStore()
	store.blockWrites = true
	us := newUploadServer(t, WithUploadStore(store))
	conn, data := connectPage(t, us.url, "?"+cookieSocketID+"=cancel-2", "")
	chunk := int(data.Uploads.Chunk)

	// A slow handler holds the processor while the reader queues the
	// start, a chunk and its cancel.
	writeJSON(t, conn, Event{T: "block", ID: 1})
	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 1, Field: "docs", Name: "big.bin", Size: int64(2 * chunk)},
	}})
	sendChunk(t, conn, 1, bytes.Repeat([]byte{1}, chunk))
	sendUploadControl(t, conn, uploadControl{Op: "cancel", Refs: []uint32{1}})
	// Wait for the reader to have read the cancel, then let the queue run.
	sock, err := us.e.GetSocket("cancel-2")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		sock.uploadMu.Lock()
		read := sock.uploadIntentRefs[1] > 0
		sock.uploadMu.Unlock()
		if read {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("reader never read the cancel")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(us.gate)

	readAck(t, conn, 1)
	writeJSON(t, conn, Event{T: "noop-event", ID: 2})
	readAck(t, conn, 2)
	if _, creates, _ := store.count(); creates != 0 {
		t.Fatalf("store asked to create %d files for a cancelled upload, want none", creates)
	}
	if got := sock.Uploads()["docs"]; len(got) != 0 {
		t.Fatalf("docs after cancel = %+v, want none", got)
	}
}

func TestUploadFullQueueStillTearsDown(t *testing.T) {
	prev := uploadStallTimeout
	uploadStallTimeout = 100 * time.Millisecond
	t.Cleanup(func() { uploadStallTimeout = prev })

	store := newMemStore()
	store.blockWrites = true
	us := newUploadServer(t, WithUploadStore(store))
	conn, _ := connectPage(t, us.url, "?"+cookieSocketID+"=stall-1", "")

	var files []uploadStartFile
	for i := range 30 {
		files = append(files, uploadStartFile{Ref: uint32(i + 1), Field: "docs", Name: fmt.Sprintf("f%d", i), Size: 2})
	}
	sendUploadControl(t, conn, uploadControl{Op: "start", Files: files})
	for _, f := range files {
		sendChunk(t, conn, f.Ref, []byte("hi"))
	}
	select {
	case <-store.writing:
	case <-time.After(5 * time.Second):
		t.Fatal("store write never started")
	}
	_ = conn.CloseNow()

	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := us.e.GetSocket("stall-1"); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("socket still registered after disconnect with a full queue")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if objects, _, aborts := store.count(); objects != 0 || aborts == 0 {
		t.Fatalf("store holds %d files with %d aborts, want none left and the stuck write aborted", objects, aborts)
	}
}

func TestAssignUploadSnapshotIdentity(t *testing.T) {
	store := newMemStore()
	us := newUploadServer(t, WithUploadStore(store))
	conn, data := connectPage(t, us.url, "?"+cookieSocketID+"=snap-1", "")
	chunk := int(data.Uploads.Chunk)
	sock, err := us.e.GetSocket("snap-1")
	if err != nil {
		t.Fatal(err)
	}
	read := func(u *Upload) string {
		f, err := u.File()
		if err != nil {
			t.Fatalf("%s: %v", u.Name, err)
		}
		defer f.Close()
		b, _ := io.ReadAll(f)
		return string(b)
	}
	stageTwo := func(first, second uint32, replaced ...uint32) {
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: first, Field: "docs", Name: "same.txt", Size: 3},
			{Ref: second, Field: "docs", Name: "same.txt", Size: 3},
		}})
		readCancelled(t, conn, replaced...)
		if r := uploadFile(t, conn, first, []byte("one"), chunk, nil); !r.Done {
			t.Fatalf("reply %+v", r)
		}
		if r := uploadFile(t, conn, second, []byte("two"), chunk, nil); !r.Done {
			t.Fatalf("reply %+v", r)
		}
	}

	t.Run("assigning the second of two same-named files", func(t *testing.T) {
		stageTwo(1, 2)
		sock.AssignUpload("docs", sock.Uploads()["docs"][1])
		got := sock.Uploads()["docs"]
		if len(got) != 2 || read(got[0]) != "one" || read(got[1]) != "two" {
			t.Fatalf("entries %+v, want both files intact", got)
		}
	})

	t.Run("clearing the second of two same-named files", func(t *testing.T) {
		stageTwo(3, 4, 1, 2)
		sock.ClearUpload("docs", sock.Uploads()["docs"][1])
		got := sock.Uploads()["docs"]
		if len(got) != 1 || read(got[0]) != "one" {
			t.Fatalf("entries %+v, want only the first file", got)
		}
	})

	t.Run("a stale copy does not undo a finished upload", func(t *testing.T) {
		sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
			{Ref: 5, Field: "docs", Name: "late.txt", Size: 4},
		}})
		// Ref 4 from the clear above, ref 3 from this start.
		readCancelled(t, conn, 4, 3)
		sendChunk(t, conn, 5, []byte("ha"))
		readReplyFor(t, conn, 5)
		snap := sock.Uploads()["docs"][0]
		if snap.Progress != 0.5 {
			t.Fatalf("progress %v, want 0.5", snap.Progress)
		}
		if r := uploadFile(t, conn, 5, []byte("lf"), chunk, nil); !r.Done {
			t.Fatalf("reply %+v", r)
		}
		sock.AssignUpload("docs", snap)
		got := sock.Uploads()["docs"]
		if len(got) != 1 || got[0].Progress != 1 || read(got[0]) != "half" {
			t.Fatalf("entry %+v, want the finished file", got)
		}
	})
}

func TestConsumeUploadsPanicRemovesFiles(t *testing.T) {
	ctx := t.Context()
	store := newMemStore()
	e := NewHttpHandler(ctx, staticHandler(), WithUploadStore(store))
	s := NewSocket(ctx, e, "consume-panic")
	for _, name := range []string{"a", "b", "c"} {
		w, err := store.Create(ctx, UploadInfo{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		key, err := w.Commit(ctx)
		if err != nil {
			t.Fatal(err)
		}
		s.AssignUpload("docs", &Upload{Name: name, key: key, store: store})
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("handler panic did not propagate")
			}
		}()
		ConsumeUploads(s, "docs", func(u *Upload) error {
			if u.Name == "b" {
				panic("consumer boom")
			}
			return nil
		})
	}()
	if objects, _, _ := store.count(); objects != 0 {
		t.Fatalf("store holds %d files after a consumer panic, want none", objects)
	}
}

func TestUploadCancelKeepsRefusal(t *testing.T) {
	store := newMemStore()
	us := newUploadServer(t, WithUploadStore(store))
	conn, data := connectPage(t, us.url, "?"+cookieSocketID+"=refusal-1", "")
	chunk := int(data.Uploads.Chunk)
	sock, err := us.e.GetSocket("refusal-1")
	if err != nil {
		t.Fatal(err)
	}

	photo := pngData(600)
	fake := bytes.Repeat([]byte("text "), 120)
	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 1, Field: "photos", Name: "real.png", Size: int64(len(photo)), Type: "image/png"},
		{Ref: 2, Field: "photos", Name: "fake.png", Size: int64(len(fake)), Type: "image/png"},
	}})
	if r := uploadFile(t, conn, 1, photo, chunk, nil); !r.Done {
		t.Fatalf("reply %+v", r)
	}
	sendChunk(t, conn, 2, fake)
	if r := readReplyFor(t, conn, 2); !strings.Contains(r.Error, ErrUploadNotAccepted.Error()) {
		t.Fatalf("reply %+v, want not accepted", r)
	}
	// What the client does on a refusal: cancel the whole batch.
	sendUploadControl(t, conn, uploadControl{Op: "cancel", Refs: []uint32{1, 2}})
	writeJSON(t, conn, Event{T: "noop-event", ID: 1})
	readAck(t, conn, 1)

	got := sock.Uploads()
	if !got.HasErrors() || len(got["photos"]) != 1 || got["photos"][0].Name != "fake.png" {
		t.Fatalf("photos %+v, want only the refused file with its error", got["photos"])
	}
	if objects, _, _ := store.count(); objects != 0 {
		t.Fatalf("store holds %d files, want the cancelled sibling removed", objects)
	}

	// A file that was only cancelled leaves nothing behind.
	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 3, Field: "docs", Name: "gone.txt", Size: 4},
	}})
	sendUploadControl(t, conn, uploadControl{Op: "cancel", Refs: []uint32{3}})
	sendChunk(t, conn, 3, []byte("gone"))
	readReplyFor(t, conn, 3)
	writeJSON(t, conn, Event{T: "noop-event", ID: 2})
	readAck(t, conn, 2)
	if docs := sock.Uploads()["docs"]; len(docs) != 0 {
		t.Fatalf("docs %+v, want a cancelled file to leave no entry", docs)
	}
}

func TestUploadRefReuseAcrossFields(t *testing.T) {
	store := newMemStore()
	us := newUploadServer(t, WithUploadStore(store))
	conn, data := connectPage(t, us.url, "?"+cookieSocketID+"=reuse-1", "")
	chunk := int(data.Uploads.Chunk)
	sock, err := us.e.GetSocket("reuse-1")
	if err != nil {
		t.Fatal(err)
	}

	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 2, Field: "docs", Name: "keep.txt", Size: 4},
	}})
	if r := uploadFile(t, conn, 2, []byte("keep"), chunk, nil); !r.Done {
		t.Fatalf("reply %+v", r)
	}
	photo := pngData(600)
	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 2, Field: "photos", Name: "p.png", Size: int64(len(photo)), Type: "image/png"},
	}})
	sendUploadControl(t, conn, uploadControl{Op: "cancel", Refs: []uint32{2}})
	writeJSON(t, conn, Event{T: "noop-event", ID: 1})
	readAck(t, conn, 1)

	docs := sock.Uploads()["docs"]
	if len(docs) != 1 || !docs[0].staged() {
		t.Fatalf("docs %+v, want keep.txt still staged", docs)
	}
	if objects, _, _ := store.count(); objects != 1 {
		t.Fatalf("store holds %d files, want keep.txt", objects)
	}
}

func TestUploadStorePanicIsRedacted(t *testing.T) {
	store := newMemStore()
	store.createPanic = "private store detail"
	us := newUploadServer(t, WithUploadStore(store))
	conn, _ := connectPage(t, us.url, "?"+cookieSocketID+"=panic-1", "")

	sendUploadControl(t, conn, uploadControl{Op: "start", Files: []uploadStartFile{
		{Ref: 1, Field: "docs", Name: "a.txt", Size: 3},
	}})
	sendChunk(t, conn, 1, []byte("abc"))
	r := readReplyFor(t, conn, 1)
	if !strings.Contains(r.Error, ErrUploadFailed.Error()) || strings.Contains(r.Error, "private") {
		t.Fatalf("reply %+v, want a generic upload failure", r)
	}
	// The socket survives the store's panic.
	writeJSON(t, conn, Event{T: "noop-event", ID: 1})
	readAck(t, conn, 1)
	sock, err := us.e.GetSocket("panic-1")
	if err != nil {
		t.Fatal(err)
	}
	if docs := sock.Uploads()["docs"]; len(docs) != 1 || docs[0].staged() {
		t.Fatalf("docs %+v, want the failed entry", docs)
	}
}

func TestRecoverUploadRedactsPanic(t *testing.T) {
	sock := NewSocket(t.Context(), nil, "recover-1")
	err := func() (err error) {
		defer recoverUpload(sock, &err)
		panic("private detail")
	}()
	if err == nil || strings.Contains(err.Error(), "private") || !errors.Is(err, ErrUploadFailed) {
		t.Fatalf("err = %v, want a generic upload failure", err)
	}
}
