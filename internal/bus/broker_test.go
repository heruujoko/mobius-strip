package bus

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/store"
)

func openTestBroker(t *testing.T) (*Broker, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "bus.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})
	return NewBroker(st), st
}

func TestBroker_ReplayThenLive(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	b, _ := openTestBroker(t)

	for i := 1; i <= 2; i++ {
		ev, err := b.Publish(ctx, domain.Event{
			Topic:   "outer.signal",
			Type:    "signal.ingested",
			ActorID: "mock",
			Payload: json.RawMessage(`{}`),
		})
		if err != nil {
			t.Fatalf("publish %d failed: %v", i, err)
		}
		if ev.Seq != int64(i) {
			t.Fatalf("expected seq %d, got %d", i, ev.Seq)
		}
	}

	subCtx, subCancel := context.WithCancel(ctx)
	defer subCancel()

	ch, err := b.Subscribe(subCtx, 0)
	if err != nil {
		t.Fatalf("subscribe failed: %v", err)
	}

	// Publish live event after subscribing.
	ev3, err := b.Publish(ctx, domain.Event{
		Topic:   "inner.task",
		Type:    "task.created",
		ActorID: "inner_mgr",
		Payload: json.RawMessage(`{"id":"t1"}`),
	})
	if err != nil {
		t.Fatalf("publish 3 failed: %v", err)
	}
	if ev3.Seq != 3 {
		t.Fatalf("expected seq 3, got %d", ev3.Seq)
	}

	var got []int64
	timeout := time.After(2 * time.Second)
	for len(got) < 3 {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("channel closed early after %v", got)
			}
			got = append(got, ev.Seq)
		case <-timeout:
			t.Fatalf("timed out waiting for events, got %v", got)
		}
	}

	if got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("expected strict sequence [1 2 3], got %v", got)
	}

	// Verify clean cancellation closes the channel.
	subCancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("expected channel to be closed after cancel")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for subscriber channel to close")
	}
}

func TestBroker_ConcurrentPublishDuringSubscribeNoGapsOrDupes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	b, _ := openTestBroker(t)

	const total = 40
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < total; i++ {
			if _, err := b.Publish(ctx, domain.Event{
				Topic:   "bus.test",
				Type:    "tick",
				ActorID: "pub",
				Payload: json.RawMessage(`{}`),
			}); err != nil {
				t.Errorf("publish %d failed: %v", i, err)
				return
			}
		}
	}()

	// Subscribe midway while publishes are actively happening.
	ch, err := b.Subscribe(ctx, 0)
	if err != nil {
		t.Fatalf("subscribe failed: %v", err)
	}

	var prev int64
	count := 0
	timeout := time.After(5 * time.Second)
	for count < total {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("channel closed early at count=%d", count)
			}
			if ev.Seq != prev+1 {
				t.Fatalf("gap or duplicate detected: prev=%d got=%d", prev, ev.Seq)
			}
			prev = ev.Seq
			count++
		case <-timeout:
			t.Fatalf("timed out at count=%d/%d", count, total)
		}
	}
	wg.Wait()
}

func TestBroker_SlowConsumerDoesNotBlockPublisher(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	b, _ := openTestBroker(t)

	subCtx, subCancel := context.WithCancel(ctx)
	ch, err := b.Subscribe(subCtx, 0)
	if err != nil {
		t.Fatalf("subscribe failed: %v", err)
	}

	// Never read from ch while publishing more events than any internal buffer.
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 300; i++ {
			if _, err := b.Publish(ctx, domain.Event{
				Topic:   "bus.flood",
				Type:    "flood",
				ActorID: "pub",
				Payload: json.RawMessage(`{}`),
			}); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("publish failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("publisher blocked on slow consumer")
	}

	// Cancel slow consumer and verify channel closes cleanly.
	subCancel()
	drainTimeout := time.After(2 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-drainTimeout:
			t.Fatal("slow consumer channel did not close after cancellation")
		}
	}
}
