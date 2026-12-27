package live

import "errors"

// ErrNoRenderer returned when no renderer has been set on the handler.
var ErrNoRenderer = errors.New("no renderer has been set on the handler")

// ErrNoEventHandler returned when a handler has no event handler for that event.
var ErrNoEventHandler = errors.New("view missing event handler")

// ErrMessageMalformed returned when a message could not be parsed correctly.
var ErrMessageMalformed = errors.New("message malformed")

// ErrNoSocket returned when a socket doesn't exist.
var ErrNoSocket = errors.New("no socket")

// ErrNotImplemented returned when an interface has not been implemented correctly.
var ErrNotImplemented = errors.New("not implemented")

// ErrMailboxFull returned when a socket's actor mailbox is full and the caller
// cannot wait for space (for example when calling Self or Render from inside an
// actor handler).
var ErrMailboxFull = errors.New("socket mailbox full")

// ErrUploadIncomplete returned for an upload whose content has not been
// received completely.
var ErrUploadIncomplete = errors.New("upload incomplete")

// ErrUploadFailed returned for an upload the server could not stage, for
// example because of a disk error. The details are logged, not sent.
var ErrUploadFailed = errors.New("upload failed")

// ErrUploadCancelled returned for an upload that was dropped before its content
// was received completely.
var ErrUploadCancelled = errors.New("upload cancelled")
