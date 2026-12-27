package live

import (
	"bytes"
	"sync"
)

const (
	// maxBacklogSize is how many bytes may wait for a client before it counts
	// as too slow. A single message may be larger.
	maxBacklogSize = 1 << 20

	// maxMergedPatchSize limits the size of merged patches, so that a slow
	// client can still receive a message before its write times out.
	maxMergedPatchSize = 64 << 10

	// eventOverhead is added to the size of the data of every event, so that
	// the number of small events is limited too.
	eventOverhead = 64
)

// backlog holds the messages of a socket, in order, while the buffer in front
// of it is full. The zero value is ready to use.
type backlog struct {
	mu     sync.Mutex
	events []Event
	size   int
	// closed is set once a message was dropped. Later ones must not arrive
	// either, as patches build on each other.
	closed bool
}

// send puts a message in the buffer, or in the backlog if it does not fit. It
// reports whether the message was queued and whether this call overflowed the
// backlog and closed it.
func (b *backlog) send(buffer chan<- Event, msg Event) (ok, overflowed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return false, false
	}
	if len(b.events) == 0 {
		select {
		case buffer <- msg:
			return true, false
		default:
		}
	}
	if len(b.events) > 0 && b.size+eventSize(msg) > maxBacklogSize {
		b.closed = true
		b.events = nil
		b.size = 0
		return false, true
	}
	if len(b.events) > 0 {
		last := &b.events[len(b.events)-1]
		before := eventSize(*last)
		if mergePatches(last, msg) {
			b.size += eventSize(*last) - before
			return true, false
		}
	}
	b.events = append(b.events, msg)
	b.size += eventSize(msg)
	return true, false
}

// refill moves messages to the buffer as far as they fit. It must be called
// after every read from the buffer.
func (b *backlog) refill(buffer chan<- Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for len(b.events) > 0 {
		select {
		case buffer <- b.events[0]:
			b.size -= eventSize(b.events[0])
			b.events[0] = Event{}
			b.events = b.events[1:]
		default:
			return
		}
	}
	b.events = nil
}

func (b *backlog) stats() (count, bytes int) {
	b.mu.Lock()
	count = len(b.events)
	bytes = b.size
	b.mu.Unlock()
	return count, bytes
}

func eventSize(e Event) int {
	return len(e.Data) + eventOverhead
}

// mergePatches adds the patches of one event to another, and reports if it
// could. Clients apply them in order, so the result is the same.
func mergePatches(to *Event, from Event) bool {
	if to.T != EventPatch || from.T != EventPatch || to.ID != 0 || from.ID != 0 {
		return false
	}
	if len(to.Data)+len(from.Data) > maxMergedPatchSize {
		return false
	}
	list := func(data []byte) bool {
		return len(data) > 2 && bytes.HasPrefix(data, []byte("[")) && bytes.HasSuffix(data, []byte("]"))
	}
	if !list(to.Data) || !list(from.Data) {
		return false
	}
	to.Data = append(to.Data[:len(to.Data)-1], ',')
	to.Data = append(to.Data, from.Data[1:]...)
	return true
}
