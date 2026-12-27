package live

import (
	"slices"
	"strings"
	"time"
)

// SocketSnapshot is a point-in-time, read-only view of a Socket actor's state
// and throughput counters.
type SocketSnapshot struct {
	ID               SocketID
	Connected        bool
	Busy             bool
	ConnectedAt      time.Time
	MailboxLen       int
	MailboxLimit     int
	OutgoingBuffered int
	BacklogLen       int
	BacklogBytes     int
	EventsHandled    uint64
	SelfHandled      uint64
	Renders          uint64
	MessagesSent     uint64
	LastRender       time.Duration
	// LastActivityAt is the timestamp of the socket's most recent activity
	// (client event, self/broadcast event, render, or outbound Send).
	// Zero if no activity has occurred yet.
	LastActivityAt time.Time
}

// EngineSnapshot is a point-in-time, read-only view of an Engine and its
// currently registered socket actors.
type EngineSnapshot struct {
	ActiveSockets    int
	TotalConnections uint64
	TotalDisconnects uint64
	TotalEvents      uint64
	TotalSelfEvents  uint64
	TotalRenders     uint64
	TotalBroadcasts  uint64
	TotalOverflows   uint64
	Sockets          []SocketSnapshot
}

// Snapshot returns a read-only view of this socket's actor mailbox, outgoing
// queue, and counters without blocking on the socket's actor goroutine. Safe
// to call from any goroutine, including inside an actor handler.
func (s *Socket) Snapshot() SocketSnapshot {
	if s == nil {
		return SocketSnapshot{}
	}
	mbLen, mbLimit := s.mailbox.stats()
	blLen, blBytes := s.backlog.stats()
	var lastActivity time.Time
	if ns := s.lastActivityUnixNs.Load(); ns > 0 {
		lastActivity = time.Unix(0, ns)
	}
	return SocketSnapshot{
		ID:               s.ID(),
		Connected:        s.Connected(),
		Busy:             s.actorBusy.Load(),
		ConnectedAt:      s.connectedAt,
		MailboxLen:       mbLen,
		MailboxLimit:     mbLimit,
		OutgoingBuffered: len(s.msgs),
		BacklogLen:       blLen,
		BacklogBytes:     blBytes,
		EventsHandled:    s.eventsHandled.Load(),
		SelfHandled:      s.selfHandled.Load(),
		Renders:          s.renders.Load(),
		MessagesSent:     s.messagesSent.Load(),
		LastRender:       time.Duration(s.lastRenderNs.Load()),
		LastActivityAt:   lastActivity,
	}
}

// Snapshot returns a read-only view of this engine's aggregate counters and
// active sockets, sorted deterministically by ConnectedAt then ID, without
// blocking on any socket's actor goroutine. Safe to call from any goroutine,
// including inside an event handler.
func (e *Engine) Snapshot() EngineSnapshot {
	if e == nil {
		return EngineSnapshot{}
	}
	snap := EngineSnapshot{
		TotalConnections: e.totalConnections.Load(),
		TotalDisconnects: e.totalDisconnects.Load(),
		TotalEvents:      e.totalEvents.Load(),
		TotalSelfEvents:  e.totalSelfEvents.Load(),
		TotalRenders:     e.totalRenders.Load(),
		TotalBroadcasts:  e.totalBroadcasts.Load(),
		TotalOverflows:   e.totalOverflows.Load(),
	}
	if e.iterateSocketsC == nil || e.done == nil {
		return snap
	}
	op := engineIterateSockets{resp: make(chan []*Socket, 1)}
	select {
	case e.iterateSocketsC <- op:
	case <-e.done:
		return snap
	}
	var sockets []*Socket
	select {
	case sockets = <-op.resp:
	case <-e.done:
		return snap
	}
	snap.ActiveSockets = len(sockets)
	snap.Sockets = make([]SocketSnapshot, len(sockets))
	for i, s := range sockets {
		snap.Sockets[i] = s.Snapshot()
	}
	slices.SortFunc(snap.Sockets, func(a, b SocketSnapshot) int {
		if cmp := a.ConnectedAt.Compare(b.ConnectedAt); cmp != 0 {
			return cmp
		}
		return strings.Compare(string(a.ID), string(b.ID))
	})
	return snap
}
