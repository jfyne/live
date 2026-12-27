package live

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type failingTransport struct {
	listenErr  error
	publishErr error
	listenDone chan struct{}
}

func (f *failingTransport) Publish(context.Context, string, Event) error {
	return f.publishErr
}

func (f *failingTransport) Listen(context.Context, *PubSub) error {
	if f.listenDone != nil {
		defer close(f.listenDone)
	}
	return f.listenErr
}

func TestPubSubLocalTransportAndReentrantSubscribe(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	var received atomic.Int32
	var wg sync.WaitGroup
	wg.Add(2)

	makeEngine := func(id SocketID, reentrant bool, ps *PubSub) *Engine {
		h := NewHandler()
		h.RenderHandler = func(context.Context, *RenderContext) (io.Reader, error) {
			return strings.NewReader("<html><body>ok</body></html>"), nil
		}
		h.HandleSelf("msg", func(context.Context, *Socket, any) (any, error) {
			if reentrant && ps != nil {
				eExtra := NewHttpHandler(ctx, h)
				ps.Subscribe("extra", eExtra)
			}
			received.Add(1)
			wg.Done()
			return nil, nil
		})
		e := NewHttpHandler(ctx, h)
		e.AddSocket(NewSocket(ctx, e, id))
		return e
	}

	transport := NewLocalTransport()
	ps := NewPubSub(ctx, transport)

	e1 := makeEngine("one", true, ps)
	e2 := makeEngine("two", false, nil)
	ps.Subscribe("room", e1)
	ps.Subscribe("room", e2)

	if err := ps.Publish(ctx, "room", Event{T: "msg", SelfData: "hello"}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for pubsub delivery")
	}
	if received.Load() != 2 {
		t.Errorf("received = %d, want 2", received.Load())
	}

	// Engine broadcast routes through PubSub.
	wg.Add(2)
	if err := e1.Broadcast("msg", "via-broadcast"); err != nil {
		t.Fatal(err)
	}
	done2 := make(chan struct{})
	go func() {
		wg.Wait()
		close(done2)
	}()
	select {
	case <-done2:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for engine broadcast via pubsub")
	}

	// Stop listener and verify Publish respects canceled ctx instead of deadlocking.
	cancel()
	stoppedTransport := NewLocalTransport()
	stoppedCtx, stoppedCancel := context.WithCancel(context.Background())
	stoppedCancel()
	if err := stoppedTransport.Listen(stoppedCtx, ps); err != nil {
		t.Fatalf("Listen on canceled ctx = %v, want nil", err)
	}
	pubCtx, pubCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer pubCancel()
	if err := stoppedTransport.Publish(pubCtx, "room", Event{T: "msg"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Publish with no listener = %v, want DeadlineExceeded", err)
	}
}

func TestPubSubFailingTransportDoesNotFatal(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ft := &failingTransport{
		listenErr:  errors.New("listen failed"),
		publishErr: errors.New("publish failed"),
		listenDone: make(chan struct{}),
	}
	ps := NewPubSub(ctx, ft)
	<-ft.listenDone

	e := NewHttpHandler(ctx, staticHandler())
	ps.Subscribe("t", e)
	if err := e.Broadcast("x", nil); err != nil {
		t.Errorf("Broadcast returned error: %v", err)
	}
	if err := ps.Publish(ctx, "t", Event{T: "x"}); !errors.Is(err, ft.publishErr) {
		t.Errorf("Publish err = %v, want %v", err, ft.publishErr)
	}
}
