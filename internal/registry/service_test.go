package registry

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestProviderSyncSharesFlightAndKeepsOtherWaiters(t *testing.T) {
	work, cancelWork := context.WithCancel(context.Background())
	t.Cleanup(cancelWork)
	flight := &providerSync{done: make(chan struct{}), cancel: cancelWork}
	s := &Service{flights: map[string]*providerSync{"steam": flight}}
	first, cancelFirst := context.WithCancel(t.Context())
	t.Cleanup(cancelFirst)
	second, cancelSecond := context.WithCancel(t.Context())
	t.Cleanup(cancelSecond)
	firstResult, secondResult := make(chan error, 1), make(chan error, 1)
	go func() { firstResult <- s.SyncProvider(first, "steam") }()
	go func() { secondResult <- s.SyncProvider(second, "steam") }()

	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		s.mu.Lock()
		joined := flight.waiters == 2
		s.mu.Unlock()
		if joined {
			break
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("both callers did not join the in-flight sync")
		}
	}
	cancelFirst()
	select {
	case err := <-firstResult:
		if !errors.Is(err, context.Canceled) || work.Err() != nil {
			t.Fatalf("caller error = %v, shared work error = %v", err, work.Err())
		}
	case <-deadline.C:
		t.Fatal("canceled caller was not released")
	}
	close(flight.done)
	select {
	case err := <-secondResult:
		if err != nil {
			t.Fatalf("remaining caller received %v", err)
		}
	case <-deadline.C:
		t.Fatal("completion was not delivered to the remaining caller")
	}
}
