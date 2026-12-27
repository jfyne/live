package live

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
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
//  4. When every file is done the client sends the form's submit event. The
//     server handles frames in the order they arrive, so the files are staged
//     before the submit handler runs.
//
// A client stops files with {"op":"cancel","refs":[1]}, which also removes
// files of those refs that are already complete. When the server drops a file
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
	Ref   uint32 `json:"ref"`
	Bytes int64  `json:"bytes,omitempty"`
	Done  bool   `json:"done,omitempty"`
	Error string `json:"error,omitempty"`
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
		writer, err := w.store.Create(w.ctx, w.info)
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
		if _, err := w.writer.Write(data); err != nil {
			return w.storeFailLocked("write", err)
		}
	}
	if w.written < w.info.Size {
		return writeResult{written: w.written, typ: w.typ}
	}
	key, err := w.writer.Commit(w.ctx)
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
	if w.writer == nil && w.key == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), uploadStoreTimeout)
	defer cancel()
	if w.writer != nil {
		if err := w.writer.Abort(ctx); err != nil {
			slog.Warn("upload store abort", "socket", w.info.SocketID, "file", w.info.Name, "err", err)
		}
		w.writer = nil
	}
	if w.key != "" {
		if err := w.store.Remove(ctx, w.key); err != nil {
			slog.Warn("upload store remove", "socket", w.info.SocketID, "key", w.key, "err", err)
		}
		w.key = ""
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

// recoverUpload turns a panic in upload handling, for example in a
// DetectContentType callback, into an internal error that closes the socket
// instead of the process.
func recoverUpload(sock *Socket, err *error) {
	if rec := recover(); rec != nil {
		slog.Error("socket upload panic", "socket", sock.ID(), "panic", rec, "stack", string(debug.Stack()))
		*err = fmt.Errorf("socket upload panic: %v", rec)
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
	// fields count toward MaxUploadSize.
	sock.uploadMu.Lock()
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
			var entries []*Upload
			for _, f := range files {
				err := &UploadError{additional: cleanUploadName(f.Name), err: ErrUploadNotFound}
				entries = append(entries, &Upload{Name: cleanUploadName(f.Name), Size: f.Size, Errors: []error{err}})
				refuse(f.Ref, err)
			}
			sock.setUploads(field, entries)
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
	return nil
}

// setUploads appends entries to the uploads of config.
func (s *Socket) setUploads(config string, entries []*Upload) {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	if s.uploads == nil {
		s.uploads = UploadContext{}
	}
	s.uploads[config] = append(s.uploads[config], entries...)
}

// cancelUploads stops receiving the files with refs, and removes their entries
// and staged files, including those already complete.
func (e *Engine) cancelUploads(sock *Socket, refs []uint32) {
	sock.uploadMu.Lock()
	var dropped []*Upload
	for config, list := range sock.uploads {
		kept := list[:0:0]
		for _, u := range list {
			if u.wsRef != 0 && slices.Contains(refs, u.wsRef) {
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
