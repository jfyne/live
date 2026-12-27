package live

import (
	"slices"
)

// AllowUploads indicates that this socket should accept uploads.
func (s *Socket) AllowUploads(config *UploadConfig) {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	s.uploadConfigs = append(s.uploadConfigs, config)
}

// UploadConfigs returns the configs for this socket.
func (s *Socket) UploadConfigs() []*UploadConfig {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	out := make([]*UploadConfig, len(s.uploadConfigs))
	copy(out, s.uploadConfigs)
	return out
}

func (s *Socket) uploadConfig(name string) *UploadConfig {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	for _, c := range s.uploadConfigs {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// Uploads returns the sockets uploads.
func (s *Socket) Uploads() UploadContext {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	out := make(UploadContext, len(s.uploads))
	for k, v := range s.uploads {
		cp := make([]*Upload, len(v))
		for i, u := range v {
			if u == nil {
				continue
			}
			cp[i] = cloneUpload(u)
		}
		out[k] = cp
	}
	return out
}

func cloneUpload(u *Upload) *Upload {
	clone := *u
	clone.Errors = slices.Clone(u.Errors)
	return &clone
}

// AssignUpload sets uploads to this socket.
//
// An upload that is a copy of an entry, as Uploads returns, replaces that
// entry and keeps its file: what the server knows of the file (its stored
// content, progress, size and detected type) stays as it is now, so a stale
// copy cannot undo a finished upload. Its Name, Errors and LastModified are
// taken from upload. A copy of an entry that no longer exists, or an upload
// made by the application, replaces the entry with the same name, whose file
// is removed.
func (s *Socket) AssignUpload(config string, upload *Upload) {
	var dropped []*Upload
	var writers []*wsUpload
	s.uploadMu.Lock()
	if s.uploads == nil {
		s.uploads = map[string][]*Upload{}
	}
	list := s.uploads[config]
	if idx := uploadIndex(list, upload); idx >= 0 {
		cur := list[idx]
		if cur != upload {
			upload.adoptFile(cur)
			if w, ok := s.uploadRefs[cur.ref]; ok && cur.ref != 0 && w.upload == cur {
				w.upload = upload
			}
			list[idx] = upload
		}
		s.uploadMu.Unlock()
		return
	}
	if upload.id != 0 {
		// A copy of an entry that is gone: its file is not its own.
		upload.releaseFile()
	}
	upload.id = s.nextUploadIDLocked()
	replaced := false
	if upload.Name != "" {
		for idx, u := range list {
			if u.Name != upload.Name {
				continue
			}
			list[idx] = upload
			if u.key == "" || u.key != upload.key {
				dropped = append(dropped, u)
				writers = s.detachWritersLocked(dropped)
			}
			replaced = true
			break
		}
	}
	if !replaced {
		s.uploads[config] = append(list, upload)
	}
	s.uploadMu.Unlock()
	s.dropUploads(dropped, writers)
}

// uploadIndex returns the index of the entry upload is, or is a copy of, or
// -1.
func uploadIndex(list []*Upload, upload *Upload) int {
	for idx, u := range list {
		if u == upload || (upload.id != 0 && u.id == upload.id) {
			return idx
		}
	}
	return -1
}

// adoptFile takes what the server knows of the file from cur, the entry
// upload is a copy of.
func (u *Upload) adoptFile(cur *Upload) {
	u.id = cur.id
	u.key = cur.key
	u.store = cur.store
	u.kept = cur.kept
	u.ref = cur.ref
	u.wsRef = cur.wsRef
	u.bytesRead = cur.bytesRead
	u.Progress = cur.Progress
	u.Size = cur.Size
	u.Type = cur.Type
}

// releaseFile forgets the file of a copy whose entry is gone.
func (u *Upload) releaseFile() {
	u.key = ""
	u.store = nil
	u.kept = false
	u.ref = 0
	u.wsRef = 0
	u.bytesRead = 0
}

// nextUploadIDLocked returns an id for a new entry.
func (s *Socket) nextUploadIDLocked() uint64 {
	s.uploadSeq++
	return s.uploadSeq
}

// ClearUploads clears this sockets upload map, removing staged files.
func (s *Socket) ClearUploads() {
	s.uploadMu.Lock()
	var dropped []*Upload
	for _, list := range s.uploads {
		dropped = append(dropped, list...)
	}
	s.uploads = map[string][]*Upload{}
	writers := s.detachWritersLocked(dropped)
	s.uploadMu.Unlock()
	s.dropUploads(dropped, writers)
}

// ClearUpload clears a specific upload from this socket, removing its staged
// file. upload is the entry, or a copy of it as Uploads returns; an upload
// made by the application clears the first entry of the same name.
func (s *Socket) ClearUpload(config string, upload *Upload) {
	s.uploadMu.Lock()
	if s.uploads == nil {
		s.uploadMu.Unlock()
		return
	}
	var dropped []*Upload
	list := s.uploads[config]
	idx := uploadIndex(list, upload)
	if idx < 0 && upload.id == 0 && upload.Name != "" {
		for i, u := range list {
			if u.Name == upload.Name {
				idx = i
				break
			}
		}
	}
	if idx >= 0 {
		dropped = append(dropped, list[idx])
		s.uploads[config] = slices.Delete(list, idx, idx+1)
	}
	writers := s.detachWritersLocked(dropped)
	s.uploadMu.Unlock()
	s.dropUploads(dropped, writers)
}

// replaceValidatedUploads replaces the uploads with next, the entries a
// validation made from the files a form lists. An entry whose file is being
// received or has been received is kept when next lists a file of the same
// name and size without errors.
func (s *Socket) replaceValidatedUploads(next UploadContext) {
	s.uploadMu.Lock()
	var dropped []*Upload
	// adopted marks the entries of next replaced by an old entry, so two
	// files of the same name and size each keep their own.
	adopted := map[*Upload]bool{}
	for config, list := range s.uploads {
		for _, old := range list {
			if old.ref == 0 && old.key == "" {
				continue
			}
			kept := false
			for i, u := range next[config] {
				if !adopted[u] && len(u.Errors) == 0 && u.Name == old.Name && u.Size == old.Size {
					next[config][i] = old
					adopted[old] = true
					kept = true
					break
				}
			}
			if !kept {
				dropped = append(dropped, old)
			}
		}
	}
	for _, list := range next {
		for _, u := range list {
			if u.id == 0 {
				u.id = s.nextUploadIDLocked()
			}
		}
	}
	s.uploads = next
	writers := s.detachWritersLocked(dropped)
	s.uploadMu.Unlock()
	s.dropUploads(dropped, writers)
}

// detachUploads removes the entries of config, stops receiving any of their
// files, and returns copies of them. Staged files are left for the caller.
func (s *Socket) detachUploads(config string) []*Upload {
	s.uploadMu.Lock()
	list := s.uploads[config]
	delete(s.uploads, config)
	writers := s.detachWritersLocked(list)
	out := make([]*Upload, 0, len(list))
	for _, u := range list {
		out = append(out, cloneUpload(u))
	}
	s.uploadMu.Unlock()
	s.dropUploads(nil, writers)
	return out
}

// detachWritersLocked unregisters the websocket writers of uploads and returns
// them so they can be aborted once uploadMu is released.
func (s *Socket) detachWritersLocked(uploads []*Upload) []*wsUpload {
	var writers []*wsUpload
	for _, u := range uploads {
		if u.ref == 0 {
			continue
		}
		if w, ok := s.uploadRefs[u.ref]; ok && w.upload == u {
			delete(s.uploadRefs, u.ref)
			writers = append(writers, w)
		}
	}
	return writers
}

// dropUploads discards uploads and writers like discardUploads, and tells the
// client that each file it sent, or is still sending, has been cancelled, so
// a batch that has not been submitted yet fails instead of being submitted
// without it. It must be called without uploadMu held.
func (s *Socket) dropUploads(uploads []*Upload, writers []*wsUpload) {
	discardUploads(uploads, writers)
	replies := make([]uploadReply, 0, len(writers)+len(uploads))
	told := map[uint32]bool{}
	for _, w := range writers {
		told[w.ref] = true
		replies = append(replies, uploadReply{Ref: w.ref, Error: (&UploadError{additional: w.info.Name, err: ErrUploadCancelled}).Error()})
	}
	for _, u := range uploads {
		if u.wsRef == 0 || told[u.wsRef] {
			continue
		}
		told[u.wsRef] = true
		replies = append(replies, uploadReply{Ref: u.wsRef, Error: (&UploadError{additional: u.Name, err: ErrUploadCancelled}).Error()})
	}
	sendUploadReplies(s, replies)
}

// discardUploads aborts writers and removes the stored files of uploads. It
// must be called without uploadMu held.
func discardUploads(uploads []*Upload, writers []*wsUpload) {
	for _, w := range writers {
		w.abort()
	}
	for _, u := range uploads {
		removeStored(u)
	}
}

// closeUploads stops receiving files and removes everything this socket
// staged. It runs when the socket is deleted.
func (s *Socket) closeUploads() {
	s.uploadMu.Lock()
	if s.uploadsClosed {
		s.uploadMu.Unlock()
		return
	}
	s.uploadsClosed = true
	var dropped []*Upload
	for _, list := range s.uploads {
		dropped = append(dropped, list...)
	}
	s.uploads = map[string][]*Upload{}
	writers := make([]*wsUpload, 0, len(s.uploadRefs))
	for _, w := range s.uploadRefs {
		writers = append(writers, w)
	}
	s.uploadRefs = nil
	s.uploadMu.Unlock()

	discardUploads(dropped, writers)
}
