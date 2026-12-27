package live

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func newBacklogSocket(t *testing.T) (*Socket, chan struct{}) {
	t.Helper()
	s := NewSocket(t.Context(), &Engine{}, "one")
	closed := make(chan struct{}, 1)
	s.closeSlow = func() {
		select {
		case closed <- struct{}{}:
		default:
		}
	}
	return s, closed
}

// drain reads messages the way a connection does.
func drain(s *Socket) []Event {
	var out []Event
	for {
		select {
		case msg := <-s.msgs:
			s.backlog.refill(s.msgs)
			out = append(out, msg)
		default:
			return out
		}
	}
}

func TestBacklogKeepsEverythingInOrder(t *testing.T) {
	s, closed := newBacklogSocket(t)
	const n = 1000
	for i := range n {
		if err := s.Send(EventPatch, []Patch{{Anchor: fmt.Sprint(i), Action: Append}}); err != nil {
			t.Fatal(err)
		}
		if i == n/2 {
			_ = s.Send("custom", nil)
		}
	}
	events := drain(s)
	next, custom := 0, -1
	for _, ev := range events {
		if ev.T == "custom" {
			custom = next
			continue
		}
		var patches []Patch
		if err := json.Unmarshal(ev.Data, &patches); err != nil {
			t.Fatal(err)
		}
		for _, p := range patches {
			if p.Anchor != fmt.Sprint(next) {
				t.Fatalf("got patch %s, want %d", p.Anchor, next)
			}
			next++
		}
	}
	if next != n {
		t.Errorf("got %d patches, want %d", next, n)
	}
	if custom != n/2+1 {
		t.Errorf("custom event came after %d patches, want %d", custom, n/2+1)
	}
	if len(events) > maxMessageBufferSize+4 {
		t.Errorf("got %d events, want waiting patches merged", len(events))
	}
	select {
	case <-closed:
		t.Error("connection was closed")
	default:
	}
}

func TestBacklogHasLimit(t *testing.T) {
	s, closed := newBacklogSocket(t)
	var calls atomic.Int32
	origCloseSlow := s.closeSlow
	s.closeSlow = func() {
		calls.Add(1)
		origCloseSlow()
	}
	for range maxMessageBufferSize {
		_ = s.Send("fill", nil)
	}
	data := strings.Repeat("x", maxBacklogSize/2)
	for range 3 {
		_ = s.Send(EventPatch, []Patch{{HTML: data}})
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("connection was not closed")
	}
	if s.backlog.size != 0 {
		t.Errorf("closed backlog has size %d, want 0", s.backlog.size)
	}
	before := len(s.msgs)
	<-s.msgs
	for range 3 {
		_ = s.Send("late", nil)
	}
	if len(s.msgs) != before-1 {
		t.Error("a message was sent after another was dropped")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("closeSlow called %d times, want 1", got)
	}
}

// A client that keeps reading may be behind for as long as it likes.
func TestBacklogLimitIsForWhatWaits(t *testing.T) {
	s, closed := newBacklogSocket(t)
	for range maxMessageBufferSize + 2 {
		_ = s.Send("fill", nil)
	}
	data := strings.Repeat("x", maxBacklogSize/20)
	for range 100 {
		_ = s.Send("large", data)
		<-s.msgs
		s.backlog.refill(s.msgs)
	}
	drain(s)
	if s.backlog.size != 0 {
		t.Errorf("empty backlog has size %d", s.backlog.size)
	}
	select {
	case <-closed:
		t.Error("connection was closed")
	default:
	}
}

func TestLargeMessageMayWait(t *testing.T) {
	s, closed := newBacklogSocket(t)
	for range maxMessageBufferSize {
		_ = s.Send("fill", nil)
	}
	_ = s.Send(EventPatch, []Patch{{HTML: strings.Repeat("x", 2*maxBacklogSize)}})
	if got := len(drain(s)); got != maxMessageBufferSize+1 {
		t.Errorf("got %d messages, want %d", got, maxMessageBufferSize+1)
	}
	select {
	case <-closed:
		t.Error("connection was closed")
	default:
	}
}

// Many updates while the client is connected but not reading, or before the
// server starts to write, must all arrive.
func TestBurstDoesNotCloseConnection(t *testing.T) {
	h := NewHandler()
	h.MountHandler = func(ctx context.Context, s *Socket) (any, error) {
		if s.Connected() {
			for i := range 100 {
				if err := s.Send("n", i); err != nil {
					return nil, err
				}
			}
		}
		return nil, nil
	}
	h.RenderHandler = func(ctx context.Context, rc *RenderContext) (io.Reader, error) {
		return strings.NewReader("<html><body>page</body></html>"), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := httptest.NewServer(NewHttpHandler(ctx, h))
	defer server.Close()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Cookie": {cookieSocketID + "=one"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	readCtx, readCancel := context.WithTimeout(ctx, 5*time.Second)
	defer readCancel()
	for next := 0; next < 100; {
		_, b, err := conn.Read(readCtx)
		if err != nil {
			t.Fatalf("after %d messages: %v", next, err)
		}
		var ev Event
		if err := json.Unmarshal(b, &ev); err != nil {
			t.Fatal(err)
		}
		if ev.T != "n" {
			continue
		}
		if string(ev.Data) != fmt.Sprint(next) {
			t.Fatalf("got message %s, want %d", ev.Data, next)
		}
		next++
	}
}

func TestMergePatchesEdgeCases(t *testing.T) {
	// Non-patch event or non-zero ID cannot merge.
	to := Event{T: "other", Data: []byte(`[{"a":1}]`)}
	if mergePatches(&to, Event{T: EventPatch, Data: []byte(`[{"a":2}]`)}) {
		t.Error("should not merge non-patch target")
	}
	to = Event{T: EventPatch, ID: 1, Data: []byte(`[{"a":1}]`)}
	if mergePatches(&to, Event{T: EventPatch, Data: []byte(`[{"a":2}]`)}) {
		t.Error("should not merge event with non-zero ID")
	}
	// Exceeding maxMergedPatchSize cannot merge.
	big := []byte(`["` + strings.Repeat("a", maxMergedPatchSize) + `"]`)
	to = Event{T: EventPatch, Data: []byte(`[{"a":1}]`)}
	if mergePatches(&to, Event{T: EventPatch, Data: big}) {
		t.Error("should not merge beyond maxMergedPatchSize")
	}
	// Empty or non-array JSON cannot merge.
	to = Event{T: EventPatch, Data: []byte(`[]`)}
	if mergePatches(&to, Event{T: EventPatch, Data: []byte(`[{"a":2}]`)}) {
		t.Error("should not merge empty array")
	}
	to = Event{T: EventPatch, Data: []byte(`{}`)}
	if mergePatches(&to, Event{T: EventPatch, Data: []byte(`[{"a":2}]`)}) {
		t.Error("should not merge non-array JSON")
	}
}
