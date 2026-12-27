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

// AssignUpload sets uploads to this socket. An upload replaces the entry with
// the same name, whose staged file is removed unless upload is a copy of it,
// as Uploads returns.
func (s *Socket) AssignUpload(config string, upload *Upload) {
	var dropped []*Upload
	var writers []*wsUpload
	s.uploadMu.Lock()
	if s.uploads == nil {
		s.uploads = map[string][]*Upload{}
	}
	if _, ok := s.uploads[config]; !ok {
		s.uploads[config] = []*Upload{}
	}
	replaced := false
	if upload.Name != "" {
		for idx, u := range s.uploads[config] {
			if u.Name == upload.Name {
				s.uploads[config][idx] = upload
				switch {
				case u == upload:
				case u.ref != 0 && u.ref == upload.ref:
					// A copy of a file being received: it keeps receiving.
					if w, ok := s.uploadRefs[u.ref]; ok && w.upload == u {
						w.upload = upload
					}
				case u.key != "" && u.key == upload.key:
					// A copy of a staged file: it keeps the file.
				default:
					dropped = append(dropped, u)
					writers = s.detachWritersLocked(dropped)
				}
				replaced = true
				break
			}
		}
	}
	if !replaced {
		s.uploads[config] = append(s.uploads[config], upload)
	}
	s.uploadMu.Unlock()
	s.dropUploads(dropped, writers)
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
// file.
func (s *Socket) ClearUpload(config string, upload *Upload) {
	s.uploadMu.Lock()
	if s.uploads == nil {
		s.uploadMu.Unlock()
		return
	}
	var dropped []*Upload
	for idx, u := range s.uploads[config] {
		if u == upload || (upload.Name != "" && u.Name == upload.Name) {
			s.uploads[config] = slices.Delete(s.uploads[config], idx, idx+1)
			dropped = append(dropped, u)
			break
		}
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
// client that each file it was still sending has been cancelled, so it stops
// waiting for it. It must be called without uploadMu held.
func (s *Socket) dropUploads(uploads []*Upload, writers []*wsUpload) {
	discardUploads(uploads, writers)
	replies := make([]uploadReply, 0, len(writers))
	for _, w := range writers {
		replies = append(replies, uploadReply{Ref: w.ref, Error: (&UploadError{additional: w.info.Name, err: ErrUploadCancelled}).Error()})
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
