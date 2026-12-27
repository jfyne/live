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
