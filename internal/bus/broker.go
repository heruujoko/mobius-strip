package bus

import (
	"context"
	"sync"

	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/store"
)

const (
	defaultSubBuffer = 256
	defaultOutBuffer = 64
)

type Broker struct {
	store *store.Store

	pubMu  sync.Mutex
	mu     sync.RWMutex
	nextID uint64
	subs   map[uint64]chan domain.Event
}

func NewBroker(st *store.Store) *Broker {
	return &Broker{
		store: st,
		subs:  make(map[uint64]chan domain.Event),
	}
}

func (b *Broker) Publish(ctx context.Context, ev domain.Event) (domain.Event, error) {
	b.pubMu.Lock()
	defer b.pubMu.Unlock()

	persisted, err := b.store.AppendEvent(ctx, ev)
	if err != nil {
		return domain.Event{}, err
	}

	b.mu.RLock()
	for _, ch := range b.subs {
		select {
		case ch <- persisted:
		default:
		}
	}
	b.mu.RUnlock()

	return persisted, nil
}

func (b *Broker) Subscribe(ctx context.Context, sinceSeq int64) (<-chan domain.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	liveCh := make(chan domain.Event, defaultSubBuffer)

	b.mu.Lock()
	b.nextID++
	subID := b.nextID
	b.subs[subID] = liveCh
	b.mu.Unlock()

	replayed, err := b.store.EventsSince(ctx, sinceSeq, 0)
	if err != nil {
		b.unsubscribe(subID)
		return nil, err
	}

	out := make(chan domain.Event, defaultOutBuffer)

	go func() {
		defer func() {
			b.unsubscribe(subID)
			close(out)
		}()

		lastSentSeq := sinceSeq

		send := func(ev domain.Event) bool {
			if ev.Seq <= lastSentSeq {
				return true
			}
			select {
			case out <- ev:
				lastSentSeq = ev.Seq
				return true
			case <-ctx.Done():
				return false
			}
		}

		for _, ev := range replayed {
			if !send(ev) {
				return
			}
		}

		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-liveCh:
				if ev.Seq <= lastSentSeq {
					continue
				}
				if ev.Seq > lastSentSeq+1 {
					missed, err := b.store.EventsSince(ctx, lastSentSeq, 0)
					if err == nil {
						for _, m := range missed {
							if m.Seq >= ev.Seq {
								break
							}
							if !send(m) {
								return
							}
						}
					}
				}
				if !send(ev) {
					return
				}
			}
		}
	}()

	return out, nil
}

func (b *Broker) unsubscribe(subID uint64) {
	b.mu.Lock()
	delete(b.subs, subID)
	b.mu.Unlock()
}
