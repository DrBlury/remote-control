package events

import (
	"sync"
	"testing"
	"time"
)

func TestBrokerDeliversToAllSubscribers(t *testing.T) {
	b := NewBroker()
	a := b.Subscribe(4)
	c := b.Subscribe(4)
	defer a.Close()
	defer c.Close()

	b.Publish(Event{Type: TypeAgent, AgentID: "agent-1"})

	for _, sub := range []*Subscription{a, c} {
		select {
		case ev := <-sub.C:
			if ev.AgentID != "agent-1" || ev.At.IsZero() {
				t.Fatalf("unexpected event %+v", ev)
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for event")
		}
	}
}

func TestBrokerFlagsLaggingSubscriberWithoutBlocking(t *testing.T) {
	b := NewBroker()
	sub := b.Subscribe(1)
	defer sub.Close()

	done := make(chan struct{})
	go func() {
		for i := 0; i < 10; i++ {
			b.Publish(Event{Type: TypeCommand})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("publish blocked on a full subscriber")
	}
	if !sub.Lagged() {
		t.Fatal("expected subscriber to be flagged as lagged")
	}
	if sub.Lagged() {
		t.Fatal("lagged flag should reset after being read")
	}
}

func TestBrokerConcurrentSubscribeUnsubscribePublish(t *testing.T) {
	b := NewBroker()
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				b.Publish(Event{Type: TypeOutput})
			}
		}
	}()
	for i := 0; i < 200; i++ {
		sub := b.Subscribe(2)
		sub.Close()
		sub.Close()
	}
	close(stop)
	wg.Wait()
	if b.SubscriberCount() != 0 {
		t.Fatalf("expected no subscribers, got %d", b.SubscriberCount())
	}
	b.Close()
	closedSub := b.Subscribe(1)
	if _, ok := <-closedSub.C; ok {
		t.Fatal("expected subscription on closed broker to be closed")
	}
}
