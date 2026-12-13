package events

import (
	"context"
	"testing"
	"time"
)

func TestPublishAssignsSharedEventID(t *testing.T) {
	bus := NewEventBus(1)
	first := make(chan Event, 3)
	second := make(chan Event, 3)
	bus.Subscribe(TaskStarted, func(event Event) { first <- event })
	bus.Subscribe(TaskStarted, func(event Event) { second <- event })

	bus.Publish(Event{Type: TaskStarted})
	bus.Publish(Event{Type: TaskStarted})
	bus.Publish(Event{Type: TaskStarted, ID: "existing"})

	read := func(ch <-chan Event) string {
		t.Helper()
		select {
		case event := <-ch:
			return event.ID
		case <-time.After(time.Second):
			t.Fatal("event was not delivered")
			return ""
		}
	}
	previous := ""
	for i := 0; i < 3; i++ {
		id, other := read(first), read(second)
		if id == "" || id != other || id == previous {
			t.Fatalf("publication %d: ids %q and %q, previous %q", i, id, other, previous)
		}
		if i == 2 && id != "existing" {
			t.Fatalf("explicit event ID changed to %q", id)
		}
		previous = id
	}
}

func TestSubscriberPanicDoesNotStopLiveDelivery(t *testing.T) {
	bus := NewEventBus(1)
	delivered := make(chan struct{}, 1)
	bus.Subscribe(TaskStarted, func(Event) { panic("test panic") })
	bus.Subscribe(TaskStarted, func(Event) { delivered <- struct{}{} })
	bus.Publish(Event{Type: TaskStarted})
	select {
	case <-delivered:
	case <-time.After(time.Second):
		t.Fatal("following subscriber did not receive event")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := bus.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestBufferedSubscriberDoesNotBlockDispatch(t *testing.T) {
	bus := NewEventBus(1)
	release := make(chan struct{})
	delivered := make(chan struct{}, 1)
	bus.SubscribeBuffered([]EventType{TaskStarted}, func(Event) { <-release })
	bus.Subscribe(TaskStarted, func(Event) { delivered <- struct{}{} })
	bus.Publish(Event{Type: TaskStarted})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	select {
	case <-delivered:
	case <-ctx.Done():
		close(release)
		t.Fatal("blocked sink held up live delivery")
	}
	close(release)
	if err := bus.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}
