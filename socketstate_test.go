package live

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestMemorySocketStateStore(t *testing.T) {
	ctx := context.Background()
	m := &MemorySocketStateStore{
		janitorFrequency: 50 * time.Millisecond,
		gets:             make(chan mssGetop),
		sets:             make(chan mssSetop),
		dels:             make(chan mssDelop),
		clean:            make(chan bool),
	}
	go m.operate(ctx)
	go m.janitor(ctx)

	ID := SocketID("a")
	state := SocketState{
		Render: []byte("test"),
	}

	if err := m.Set(ID, state, 100*time.Millisecond); err != nil {
		t.Error(err)
	}
	s, err := m.Get(ID)
	if err != nil {
		t.Error(fmt.Errorf("initial get: %w", err))
	}
	if string(s.Render) != string(state.Render) {
		t.Error("state doesnt match")
	}
	time.Sleep(150 * time.Millisecond)
	_, err = m.Get(ID)
	if err == nil {
		t.Error(fmt.Errorf("state should be clear: %w", err))
	}
}

func TestMemorySocketStateStoreLifecycleAndExpiry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	m := NewMemorySocketStateStore(ctx)

	if err := m.Set("expiring", SocketState{Data: "v"}, -time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get("expiring"); err != ErrNoState {
		t.Errorf("expired Get err = %v, want ErrNoState", err)
	}

	if err := m.Set("keep", SocketState{Data: "ok"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := m.Delete("keep"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get("keep"); err != ErrNoState {
		t.Errorf("deleted Get err = %v, want ErrNoState", err)
	}

	cancel()
	<-m.done
	if _, err := m.Get("keep"); err != ErrNoState {
		t.Errorf("Get after cancel err = %v, want ErrNoState", err)
	}
	if err := m.Set("keep", SocketState{}, time.Second); err != context.Canceled {
		t.Errorf("Set after cancel err = %v, want context.Canceled", err)
	}
	if err := m.Delete("keep"); err != context.Canceled {
		t.Errorf("Delete after cancel err = %v, want context.Canceled", err)
	}
}
