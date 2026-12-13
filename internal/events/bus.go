package events

import (
	"context"
	"crypto/rand"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

type EventHandler func(event Event)

// SubscriptionID identifies a subscription so it can be cancelled.
type SubscriptionID uint64

type subscription struct {
	id      SubscriptionID
	handler EventHandler
}

type EventBus struct {
	subscribers map[EventType][]subscription
	buffered    []chan Event
	consumers   sync.WaitGroup
	mutex       sync.RWMutex
	eventChan   chan Event
	workers     int
	drained     chan struct{}
	closed      bool
	nextID      SubscriptionID
	dropped     atomic.Uint64
}

func NewEventBus(workerCount int) *EventBus {
	b := &EventBus{
		subscribers: map[EventType][]subscription{},
		eventChan:   make(chan Event, 1000), // Buffered channel
		workers:     max(1, workerCount),
		drained:     make(chan struct{}),
	}
	b.start()
	return b
}

func (b *EventBus) start() {
	count := b.workers
	for i := 0; i < count; i++ {
		go func() {
			defer b.workerDone()
			for event := range b.eventChan {
				b.dispatch(event)
			}
		}()
	}
}

func (b *EventBus) dispatch(event Event) {
	b.mutex.RLock()
	subs := append([]subscription{}, b.subscribers[event.Type]...)
	b.mutex.RUnlock()

	for _, sub := range subs {
		deliver(sub, event)
	}
}

func deliver(sub subscription, event Event) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("event subscriber panicked", "subscription", sub.id, "event", event.Type)
		}
	}()
	sub.handler(event)
}

func (b *EventBus) RecordDroppedDelivery() { b.dropped.Add(1) }

func (b *EventBus) Dropped() uint64 {
	return b.dropped.Load()
}

// Subscribe registers a handler and returns a SubscriptionID that can be used
// to Unsubscribe later. This is critical for WebSocket connections to avoid leaks.
func (b *EventBus) Subscribe(eventType EventType, handler EventHandler) SubscriptionID {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	if b.closed {
		return 0
	}
	b.nextID++
	id := b.nextID
	b.subscribers[eventType] = append(b.subscribers[eventType], subscription{id: id, handler: handler})
	return id
}

// SubscribeBuffered isolates a slow sink with one bounded queue for its event types.
// The bus drains queued deliveries during shutdown.
func (b *EventBus) SubscribeBuffered(types []EventType, handler EventHandler) {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	if b.closed || len(types) == 0 {
		return
	}
	queue := make(chan Event, 256)
	b.buffered = append(b.buffered, queue)
	b.nextID++
	sink := subscription{id: b.nextID, handler: handler}
	for _, kind := range types {
		b.subscribers[kind] = append(b.subscribers[kind], subscription{id: sink.id, handler: func(event Event) {
			select {
			case queue <- event:
			default:
				b.dropped.Add(1)
			}
		}})
	}
	b.consumers.Go(func() {
		for event := range queue {
			deliver(sink, event)
		}
	})
}

// Unsubscribe removes the subscription with the given ID from the given event type.
func (b *EventBus) Unsubscribe(eventType EventType, id SubscriptionID) {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	subs := b.subscribers[eventType]
	out := subs[:0]
	for _, s := range subs {
		if s.id != id {
			out = append(out, s)
		}
	}
	clear(subs[len(out):])
	b.subscribers[eventType] = out
}

func (b *EventBus) Publish(event Event) {
	if event.ID == "" {
		event.ID = rand.Text()
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now()
	}
	b.mutex.RLock()
	defer b.mutex.RUnlock()
	if b.closed {
		return
	}
	select {
	case b.eventChan <- event:
	default:
		b.dropped.Add(1)
	}
}

func (b *EventBus) workerDone() {
	b.mutex.Lock()
	b.workers--
	if b.workers != 0 {
		b.mutex.Unlock()
		return
	}
	for _, queue := range b.buffered {
		close(queue)
	}
	b.mutex.Unlock()
	b.consumers.Wait()
	close(b.drained)
}

func (b *EventBus) Shutdown(ctx context.Context) error {
	b.mutex.Lock()
	if !b.closed {
		b.closed = true
		close(b.eventChan)
	}
	b.mutex.Unlock()
	select {
	case <-b.drained:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
