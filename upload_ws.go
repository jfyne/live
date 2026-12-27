package live

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Files are uploaded over the websocket of the page:
//
//  1. The connect event carries {"uploads":{"chunk":N}} when the server takes
//     uploads, N being the most content bytes one binary frame may carry.
//  2. The client sends a text event {"t":"live:upload","d":{"op":"start",
//     "files":[{"ref":1,"field":"photos","name":"a.png","size":1234,
//     "type":"image/png","lastModified":1700000000000}]}}. Each ref is a
//     non-zero uint32 that is not in use on the socket. The server checks the
//     files against the socket's UploadConfigs and the engine's MaxUploadSize
//     and makes an entry for each. It answers {"ref":1,"error":"..."} for each
//     file it refuses and {"ref":1,"done":true} for each empty file it accepts;
//     other accepted files get no answer yet. A start replaces the earlier
//     entries of the fields it lists.
//  3. The client sends each file as binary frames: the file's ref as a
//     big-endian uint32 followed by 1 to N bytes of content. The server answers
//     every frame with {"ref":1,"bytes":n}, n being the bytes received for the
//     file so far, and the client keeps a bounded number of bytes unacked. The
//     answer to the frame that completes the declared size is
//     {"ref":1,"bytes":n,"done":true} once the content type has been checked,
//     or {"ref":1,"error":"..."}.
//  4. When every file is done the client sends the form's submit event, with
//     the refs of its files in "u". The server handles frames in the order
//     they arrive, so the files are staged before the submit handler runs. If
//     one of them has been dropped meanwhile, the handler does not run: the
//     server answers {"submit":7,"error":"..."} before the ack, and drops the
//     rest of the batch.
//
// A client stops files with {"op":"cancel","refs":[1]}, which also removes
// files of those refs that are already complete, keeping only the entries of
// refused files for their errors. The reader interrupts the store calls of
// files a cancel or replacing start covers as soon as it reads it. A ref names
// one file at a time: a start that reuses the ref of a complete file retires
// it. When the server drops a file
// the client is still sending, for example because a validation no longer
// lists it, it answers {"ref":1,"error":"..."}; a frame for a ref it does not
// know is answered the same way. A malformed control event is answered with an
// "err" event, and frames shorter than 4 bytes are ignored. Files that are not
// consumed when the socket closes are removed.

const (
	// eventUpload is the type of the upload control events in both
	// directions. Handlers never see it.
	eventUpload = "live:upload"
	// uploadRefLen is the length of the ref at the start of a binary frame.
	uploadRefLen = 4
	// maxUploadChunk is the largest chunk the server asks a client to send.
	maxUploadChunk = 64 * 1024
)

// uploadConnectData tells the client that it can upload over the websocket,
// and how big each chunk may be.
type uploadConnectData struct {
	Chunk int64 `json:"chunk"`
}

// uploadChunkSize is the largest chunk of content a client may put in one
// binary frame, so frames stay within MaxMessageSize. It is 0 when frames
// cannot carry content.
func (e *Engine) uploadChunkSize() int64 {
	if e.MaxMessageSize < 0 {
		return maxUploadChunk
	}
	return max(min(e.MaxMessageSize-uploadRefLen, maxUploadChunk), 0)
}

type uploadControl struct {
	Op    string            `json:"op"`
	Files []uploadStartFile `json:"files,omitempty"`
	Refs  []uint32          `json:"refs,omitempty"`
}

type uploadStartFile struct {
	Ref          uint32          `json:"ref"`
	Field        string          `json:"field"`
	Name         string          `json:"name"`
	Size         int64           `json:"size"`
	Type         string          `json:"type"`
	LastModified json.RawMessage `json:"lastModified,omitempty"`
}

// uploadReply is the server's answer about one file.
type uploadReply struct {
	Ref uint32 `json:"ref,omitempty"`
	// Submit is the ID of a submit event that was not run because a file
	// it was sent with is no longer staged.
	Submit int    `json:"submit,omitempty"`
	Bytes  int64  `json:"bytes,omitempty"`
	Done   bool   `json:"done,omitempty"`
	Error  string `json:"error,omitempty"`
}

// wsUpload is a file being received over the websocket. Its first bytes are
// held until its content type has been checked, then it is written to the
// store, so refused content never reaches the store.
type wsUpload struct {
	ref      uint32
	config   *UploadConfig
	store    UploadStore
	info     UploadInfo
	maxChunk int64

	// ctx is passed to the store for this file. cancel is called once the
	// file is complete or discarded.
	ctx    context.Context
	cancel context.CancelFunc

	// upload is the entry of the file. It is guarded by the socket's uploadMu.
	upload *Upload

	// busy is set while a store call for the file is running.
	busy atomic.Bool

	mu     sync.Mutex
	writer UploadWriter
	// key is set once the file is committed.
	key string
	// written is the number of bytes received.
	written int64
	// pending holds the first bytes until the content type is known.
	pending []byte
	typ     string
	closed  bool
}

type writeResult struct {
	written int64
	done    bool
	typ     string
	key     string
	err     error
}

// write appends a chunk of the file. The content type is checked once
// sniffLen bytes, or the whole file, have arrived, and only then is the file
// created in the store. The file is committed when the declared size has
// arrived. On an error the file is discarded.
func (w *wsUpload) write(data []byte) writeResult {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return writeResult{err: ErrUploadCancelled}
	}
	if w.ctx.Err() != nil {
		// Interrupted by a cancel, a replacing start or a stalled queue.
		return w.failLocked(ErrUploadCancelled)
	}
	if w.maxChunk > 0 && int64(len(data)) > w.maxChunk {
		return w.failLocked(&UploadError{additional: w.info.Name, err: ErrUploadMalformed})
	}
	if int64(len(data)) > w.info.Size-w.written {
		return w.failLocked(&UploadError{additional: w.info.Name, err: ErrUploadTooLarge})
	}
	w.written += int64(len(data))
	if w.writer == nil {
		w.pending = append(w.pending, data...)
		if len(w.pending) < sniffLen && w.written < w.info.Size {
			return writeResult{written: w.written}
		}
		typ, err := w.config.detectSafely(w.pending[:min(len(w.pending), sniffLen)])
		if err != nil {
			slog.Error("detect upload content type", "file", w.info.Name, "err", err)
			return w.failLocked(&UploadError{additional: w.info.Name, err: ErrUploadFailed})
		}
		if !w.config.accepts(typ) {
			return w.failLocked(&UploadError{additional: w.info.Name, err: ErrUploadNotAccepted})
		}
		w.typ = typ
		w.info.Type = typ
		var writer UploadWriter
		err = w.storeCall(func() (err error) {
			writer, err = w.store.Create(w.ctx, w.info)
			return err
		})
		if err != nil {
			return w.storeFailLocked("create", err)
		}
		if writer == nil {
			return w.storeFailLocked("create", errors.New("store returned no writer"))
		}
		w.writer = writer
		data, w.pending = w.pending, nil
	}
	if len(data) > 0 {
		err := w.storeCall(func() error {
			_, err := w.writer.Write(data)
			return err
		})
		if err != nil {
			return w.storeFailLocked("write", err)
		}
	}
	if w.written < w.info.Size {
		return writeResult{written: w.written, typ: w.typ}
	}
	var key string
	err := w.storeCall(func() (err error) {
		key, err = w.writer.Commit(w.ctx)
		return err
	})
	if err == nil && key == "" {
		err = errors.New("store committed the file without a key")
	}
	if err != nil {
		return w.storeFailLocked("commit", err)
	}
	w.writer = nil
	w.key = key
	w.closed = true
	w.cancel()
	return writeResult{written: w.written, done: true, typ: w.typ, key: key}
}

// storeFailLocked fails the file after a store error, which is logged and not
// sent to the client. An error caused by the file being discarded meanwhile
// is reported as a cancellation.
func (w *wsUpload) storeFailLocked(op string, err error) writeResult {
	if w.ctx.Err() != nil {
		return w.failLocked(ErrUploadCancelled)
	}
	slog.Error("upload store "+op, "socket", w.info.SocketID, "file", w.info.Name, "err", err)
	return w.failLocked(&UploadError{additional: w.info.Name, err: ErrUploadFailed})
}

// storeCall runs a call into the store, marking the file busy for the stall
// check and turning a panic into an error, so a faulty store cannot take down
// the event processor.
func (w *wsUpload) storeCall(call func() error) (err error) {
	w.busy.Store(true)
	defer w.busy.Store(false)
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("store panic: %v\n%s", rec, debug.Stack())
		}
	}()
	return call()
}

// safeStoreCleanup runs a store cleanup call, logging an error or panic
// instead of passing it on: cleanup runs on handlers and on teardown.
func safeStoreCleanup(op string, socket SocketID, call func(ctx context.Context) error) {
	ctx, cancel := context.WithTimeout(context.Background(), uploadStoreTimeout)
	defer cancel()
	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("upload store "+op+" panic", "socket", socket, "panic", rec, "stack", string(debug.Stack()))
		}
	}()
	if err := call(ctx); err != nil {
		slog.Warn("upload store "+op, "socket", socket, "err", err)
	}
}

func (w *wsUpload) failLocked(err error) writeResult {
	w.discardLocked()
	return writeResult{err: err}
}

// discardLocked stops receiving the file and removes whatever the store holds
// of it.
func (w *wsUpload) discardLocked() {
	w.closed = true
	w.pending = nil
	w.cancel()
	if w.writer != nil {
		writer := w.writer
		w.writer = nil
		safeStoreCleanup("abort", w.info.SocketID, writer.Abort)
	}
	if w.key != "" {
		key := w.key
		w.key = ""
		safeStoreCleanup("remove", w.info.SocketID, func(ctx context.Context) error {
			return w.store.Remove(ctx, key)
		})
	}
}

// abort stops receiving the file and removes it. The store's context is
// cancelled first, so a write that is waiting on it returns.
func (w *wsUpload) abort() {
	w.cancel()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.discardLocked()
}

// handleUploadControl handles an upload control event from the client. It
// runs on the socket's event processor, outside the actor. Store calls for the
// files it starts use uploadCtx, which ends when the client disconnects.
func (e *Engine) handleUploadControl(ctx, uploadCtx context.Context, sock *Socket, msg Event) (err error) {
	defer recoverUpload(sock, &err)
	var c uploadControl
	if err := json.Unmarshal(msg.Data, &c); err != nil {
		return fmt.Errorf("%w: %w", ErrUploadMalformed, err)
	}
	sock.releaseUploadIntent(c)
	switch c.Op {
	case "start":
		e.startUploads(uploadCtx, sock, c.Files)
	case "cancel":
		e.cancelUploads(sock, c.Refs)
	default:
		return fmt.Errorf("%w: unknown upload op %q", ErrUploadMalformed, c.Op)
	}
	return sock.Render(ctx)
}

// recoverUpload turns a panic in upload handling into an internal error that
// closes the socket instead of the process. The panic is logged; the error
// the client is sent carries none of it.
func recoverUpload(sock *Socket, err *error) {
	if rec := recover(); rec != nil {
		slog.Error("socket upload panic", "socket", sock.ID(), "panic", rec, "stack", string(debug.Stack()))
		*err = fmt.Errorf("socket upload panic: %w", ErrUploadFailed)
	}
}

// startUploads makes an entry for each file a client is about to send, and
// gets ready to receive those it accepts. A field's earlier entries are
// replaced.
func (e *Engine) startUploads(ctx context.Context, sock *Socket, files []uploadStartFile) {
	var replies []uploadReply
	refuse := func(ref uint32, err error) {
		replies = append(replies, uploadReply{Ref: ref, Error: err.Error()})
	}

	// Group the files by field, in the order the client listed them.
	var fields []string
	byField := map[string][]uploadStartFile{}
	for _, f := range files {
		if _, ok := byField[f.Field]; !ok {
			fields = append(fields, f.Field)
		}
		byField[f.Field] = append(byField[f.Field], f)
	}

	// Replace the entries of these fields, so the files staged for other
	// fields count toward MaxUploadSize. A ref names one file at a time:
	// complete files the client sent under a ref it now reuses can no longer
	// be cancelled or reported by it.
	sock.uploadMu.Lock()
	refs := make(map[uint32]bool, len(files))
	for _, f := range files {
		refs[f.Ref] = true
	}
	for _, list := range sock.uploads {
		for _, u := range list {
			if u.ref == 0 && refs[u.wsRef] {
				u.wsRef = 0
			}
		}
	}
	var dropped []*Upload
	var staged int64
	for config, list := range sock.uploads {
		if _, ok := byField[config]; ok {
			dropped = append(dropped, list...)
			continue
		}
		for _, u := range list {
			if u.ref != 0 || u.key != "" {
				staged += u.Size
			}
		}
	}
	for _, field := range fields {
		delete(sock.uploads, field)
	}
	writers := sock.detachWritersLocked(dropped)
	sock.uploadMu.Unlock()
	sock.dropUploads(dropped, writers)

	// Refuse the whole start when its files do not fit, without letting
	// huge sizes overflow the sum.
	tooBig := false
	if limit := e.MaxUploadSize; limit > 0 {
		total := min(staged, limit)
		for _, f := range files {
			if f.Size < 0 {
				continue
			}
			if f.Size > limit-total {
				tooBig = true
				break
			}
			total += f.Size
		}
	}

	for _, field := range fields {
		files := byField[field]
		config := sock.uploadConfig(field)
		if config == nil {
			// Refuse without keeping an entry, so arbitrary field names
			// cannot grow the socket's state.
			for _, f := range files {
				refuse(f.Ref, &UploadError{additional: cleanUploadName(f.Name), err: ErrUploadNotFound})
			}
			continue
		}
		var entries []*Upload
		if config.MaxFiles > 0 && len(files) > config.MaxFiles {
			entries = append(entries, &Upload{Errors: []error{&UploadError{err: ErrUploadTooManyFiles}}})
			for _, f := range files {
				refuse(f.Ref, &UploadError{err: ErrUploadTooManyFiles})
			}
			sock.setUploads(field, entries)
			continue
		}
		for _, f := range files {
			u := &Upload{
				Name:         cleanUploadName(f.Name),
				Size:         f.Size,
				Type:         f.Type,
				LastModified: lastModified(f.LastModified),
			}
			entries = append(entries, u)
			switch {
			case f.Ref == 0 || f.Size < 0:
				u.Errors = append(u.Errors, &UploadError{additional: u.Name, err: ErrUploadMalformed})
			case tooBig, config.MaxSize > 0 && f.Size > config.MaxSize:
				u.Errors = append(u.Errors, &UploadError{additional: u.Name, err: ErrUploadTooLarge})
			case !config.acceptsClaimed(f.Type):
				u.Errors = append(u.Errors, &UploadError{additional: u.Name, err: ErrUploadNotAccepted})
			}
			if len(u.Errors) > 0 {
				refuse(f.Ref, u.Errors[0])
				continue
			}
			if err := sock.beginUpload(ctx, config, u, f.Ref); err != nil {
				u.Errors = append(u.Errors, err)
				refuse(f.Ref, err)
			}
		}
		sock.setUploads(field, entries)
	}

	// Empty files are complete as soon as they start.
	for _, f := range files {
		if f.Size == 0 && f.Ref != 0 {
			if r, ok := sock.receiveChunk(f.Ref, nil); ok {
				replies = append(replies, r)
			}
		}
	}
	sendUploadReplies(sock, replies)
}

// beginUpload registers the file of u under ref, ready for its content. The
// store's context for the file is derived from ctx, which ends when the client
// disconnects, so a disconnect stops a store call at once.
func (s *Socket) beginUpload(ctx context.Context, config *UploadConfig, u *Upload, ref uint32) error {
	var maxChunk int64
	if s.engine != nil {
		maxChunk = s.engine.uploadChunkSize()
	}
	w := &wsUpload{
		ref:      ref,
		config:   config,
		store:    s.engine.uploadStore(),
		info:     UploadInfo{SocketID: s.ID(), Field: config.Name, Name: u.Name, Size: u.Size},
		maxChunk: maxChunk,
		upload:   u,
	}
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	if s.uploadsClosed {
		return ErrNoSocket
	}
	if _, used := s.uploadRefs[ref]; used {
		return &UploadError{additional: u.Name, err: ErrUploadMalformed}
	}
	// The writer's context is cancelled when the file completes or is
	// discarded, which every registered writer eventually is.
	w.ctx, w.cancel = context.WithCancel(ctx)
	if s.uploadRefs == nil {
		s.uploadRefs = map[uint32]*wsUpload{}
	}
	u.ref = ref
	u.wsRef = ref
	s.uploadRefs[ref] = w
	if s.uploadIntentRefs[ref] > 0 || s.uploadIntentFields[config.Name] > 0 {
		// A cancel or replacing start for it is already queued.
		w.cancel()
	}
	return nil
}

// checkSubmittedUploads reports why a submit sent with the files of refs must
// not run: one of them is not staged as a complete file without errors. The
// files of a refused submit are dropped, so a later submit cannot consume
// part of its batch.
func (s *Socket) checkSubmittedUploads(refs []uint32) error {
	if len(refs) == 0 {
		return nil
	}
	s.uploadMu.Lock()
	var refusal error
	for _, ref := range refs {
		u := s.uploadByRefLocked(ref)
		switch {
		case u == nil:
			refusal = &UploadError{err: ErrUploadCancelled}
		case len(u.Errors) > 0:
			refusal = u.Errors[0]
		case !u.staged():
			refusal = &UploadError{additional: u.Name, err: ErrUploadIncomplete}
		}
		if refusal != nil {
			break
		}
	}
	if refusal == nil {
		s.uploadMu.Unlock()
		return nil
	}
	var dropped []*Upload
	for config, list := range s.uploads {
		kept := list[:0:0]
		for _, u := range list {
			if u.wsRef != 0 && slices.Contains(refs, u.wsRef) {
				dropped = append(dropped, u)
				continue
			}
			kept = append(kept, u)
		}
		s.uploads[config] = kept
	}
	writers := s.detachWritersLocked(dropped)
	s.uploadMu.Unlock()
	discardUploads(dropped, writers)
	return refusal
}

// uploadByRefLocked returns the entry of the file sent under ref.
func (s *Socket) uploadByRefLocked(ref uint32) *Upload {
	if ref == 0 {
		return nil
	}
	for _, list := range s.uploads {
		for _, u := range list {
			if u.wsRef == ref {
				return u
			}
		}
	}
	return nil
}

// setUploads appends entries to the uploads of config.
func (s *Socket) setUploads(config string, entries []*Upload) {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	if s.uploads == nil {
		s.uploads = UploadContext{}
	}
	for _, u := range entries {
		if u.id == 0 {
			u.id = s.nextUploadIDLocked()
		}
	}
	s.uploads[config] = append(s.uploads[config], entries...)
}

// cancelUploads stops receiving the files with refs, and removes their entries
// and stored files, including those already complete. An entry with errors
// stays, without its ref, so the reason a file was refused is still rendered
// after the client cancels the rest of its batch.
func (e *Engine) cancelUploads(sock *Socket, refs []uint32) {
	sock.uploadMu.Lock()
	var dropped []*Upload
	for config, list := range sock.uploads {
		kept := list[:0:0]
		for _, u := range list {
			if u.wsRef != 0 && slices.Contains(refs, u.wsRef) {
				if u.ref == 0 && refused(u) {
					u.wsRef = 0
					kept = append(kept, u)
					continue
				}
				dropped = append(dropped, u)
				continue
			}
			kept = append(kept, u)
		}
		sock.uploads[config] = kept
	}
	writers := sock.detachWritersLocked(dropped)
	sock.uploadMu.Unlock()
	discardUploads(dropped, writers)
}

// interruptUploadsLocked cancels the store calls of the files being received
// under refs, or for fields, without waiting for them. uploadMu is held.
func (s *Socket) interruptUploadsLocked(refs []uint32, fields []string) {
	for _, w := range s.uploadRefs {
		if slices.Contains(refs, w.ref) || slices.Contains(fields, w.info.Field) {
			w.cancel()
		}
	}
}

// refused reports whether u has an error other than being cancelled.
func refused(u *Upload) bool {
	for _, err := range u.Errors {
		if !errors.Is(err, ErrUploadCancelled) {
			return true
		}
	}
	return false
}

// interruptStalledUploads cancels every file being received when one of them
// is stuck in a store call. It runs when the event queue has stayed full,
// which stops the reader from seeing a disconnect or a cancel, and reports
// whether anything was cancelled.
func (s *Socket) interruptStalledUploads() bool {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	stalled := false
	for _, w := range s.uploadRefs {
		if w.busy.Load() {
			stalled = true
			break
		}
	}
	if !stalled {
		return false
	}
	for _, w := range s.uploadRefs {
		w.cancel()
	}
	return true
}

// peekUploadControl runs on the websocket reader, ahead of the event queue.
// It interrupts the files a control event is about to cancel or replace, so
// the event is not stuck behind a store call that waits for it, and keeps the
// event's intent until the event is handled, in order, so a file it covers
// that only starts meanwhile is interrupted as it starts. Other events are
// ignored.
func (s *Socket) peekUploadControl(data []byte) {
	if !bytes.Contains(data, []byte(eventUpload)) {
		return
	}
	c, ok := parseUploadControl(data)
	if !ok {
		return
	}
	refs, fields := c.intent()
	if len(refs) == 0 && len(fields) == 0 {
		return
	}
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	if s.uploadIntentRefs == nil {
		s.uploadIntentRefs = map[uint32]int{}
		s.uploadIntentFields = map[string]int{}
	}
	for _, r := range refs {
		s.uploadIntentRefs[r]++
	}
	for _, f := range fields {
		s.uploadIntentFields[f]++
	}
	s.interruptUploadsLocked(refs, fields)
}

// releaseUploadIntent forgets the intent peekUploadControl kept for c, which
// is being handled now.
func (s *Socket) releaseUploadIntent(c uploadControl) {
	refs, fields := c.intent()
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	for _, r := range refs {
		if s.uploadIntentRefs[r] <= 1 {
			delete(s.uploadIntentRefs, r)
		} else {
			s.uploadIntentRefs[r]--
		}
	}
	for _, f := range fields {
		if s.uploadIntentFields[f] <= 1 {
			delete(s.uploadIntentFields, f)
		} else {
			s.uploadIntentFields[f]--
		}
	}
}

// parseUploadControl reads an upload control event from a websocket message.
func parseUploadControl(data []byte) (uploadControl, bool) {
	var m Event
	if err := json.Unmarshal(data, &m); err != nil || m.T != eventUpload {
		return uploadControl{}, false
	}
	var c uploadControl
	if err := json.Unmarshal(m.Data, &c); err != nil {
		return uploadControl{}, false
	}
	return c, true
}

// intent returns the refs a cancel stops and the fields a start replaces.
func (c uploadControl) intent() ([]uint32, []string) {
	switch c.Op {
	case "cancel":
		return c.Refs, nil
	case "start":
		fields := make([]string, 0, len(c.Files))
		for _, f := range c.Files {
			if !slices.Contains(fields, f.Field) {
				fields = append(fields, f.Field)
			}
		}
		return nil, fields
	}
	return nil, nil
}

// handleUploadChunk handles a binary frame carrying part of a file. It runs on
// the socket's event processor, outside the actor. Frames for files that are
// unknown, cancelled or failed are dropped, and answered with an error.
func (e *Engine) handleUploadChunk(ctx context.Context, sock *Socket, frame []byte) (err error) {
	defer recoverUpload(sock, &err)
	if len(frame) < uploadRefLen {
		slog.Warn("dropped binary frame without upload ref", "socket", sock.ID(), "len", len(frame))
		return nil
	}
	ref := binary.BigEndian.Uint32(frame[:uploadRefLen])
	reply, ok := sock.receiveChunk(ref, frame[uploadRefLen:])
	if !ok {
		// The file was refused, failed or cancelled: make sure the client
		// stops sending it.
		sendUploadReplies(sock, []uploadReply{{Ref: ref, Error: ErrUploadCancelled.Error()}})
		return nil
	}
	sendUploadReplies(sock, []uploadReply{reply})

	now := time.Now()
	sock.uploadMu.Lock()
	render := reply.Done || reply.Error != "" || now.Sub(sock.uploadLastRender) >= uploadRenderInterval
	if render {
		sock.uploadLastRender = now
	}
	sock.uploadMu.Unlock()
	if !render {
		return nil
	}
	return sock.Render(ctx)
}

// receiveChunk writes data to the file with ref and updates its entry. It
// returns false when there is no such file.
func (s *Socket) receiveChunk(ref uint32, data []byte) (uploadReply, bool) {
	s.uploadMu.Lock()
	w := s.uploadRefs[ref]
	s.uploadMu.Unlock()
	if w == nil {
		return uploadReply{}, false
	}

	res := w.write(data)

	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	if s.uploadRefs[ref] != w {
		// Cancelled while the chunk was written, the writer has been aborted.
		return uploadReply{}, false
	}
	u := w.upload
	switch {
	case res.err != nil:
		delete(s.uploadRefs, ref)
		u.ref = 0
		u.Progress = 0
		u.Errors = append(u.Errors, res.err)
		return uploadReply{Ref: ref, Error: res.err.Error()}, true
	case res.done:
		delete(s.uploadRefs, ref)
		u.ref = 0
		u.key = res.key
		u.store = w.store
		u.Type = res.typ
		u.bytesRead = res.written
		u.Progress = 1
		return uploadReply{Ref: ref, Bytes: res.written, Done: true}, true
	default:
		u.bytesRead = res.written
		if u.Size > 0 {
			u.Progress = float32(res.written) / float32(u.Size)
		}
		if res.typ != "" {
			u.Type = res.typ
		}
		return uploadReply{Ref: ref, Bytes: res.written}, true
	}
}

func sendUploadReplies(sock *Socket, replies []uploadReply) {
	for _, r := range replies {
		if err := sock.Send(eventUpload, r); err != nil {
			slog.Error("send upload reply", "socket", sock.ID(), "err", err)
		}
	}
}

// lastModified formats the lastModified a client sent, milliseconds since the
// epoch, as RFC 3339.
func lastModified(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var ms float64
	if err := json.Unmarshal(raw, &ms); err == nil && ms > 0 {
		return time.UnixMilli(int64(ms)).UTC().Format(time.RFC3339)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return ""
}

// uploadErr reports an error from an upload frame. A malformed frame is sent
// to the client as an event error and the connection stays open. It returns
// false when the event processor must stop.
func (e *Engine) uploadErr(err error, sendEventErr func(ErrorEvent) bool, sendInternalErr func(error) bool) bool {
	switch {
	case errors.Is(err, ErrUploadMalformed):
		return sendEventErr(ErrorEvent{Source: Event{T: eventUpload}, Err: err.Error()})
	case errors.Is(err, context.Canceled):
		return false
	default:
		sendInternalErr(fmt.Errorf("socket handle error: %w", err))
		return false
	}
}
