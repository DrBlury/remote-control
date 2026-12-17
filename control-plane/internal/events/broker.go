// Package events provides an in-process publish/subscribe broker used to push
// live state changes (agent presence, command progress, output chunks) to web
// clients over Server-Sent Events.
package events

import (
	"sync"
	"sync/atomic"
	"time"
)

// Event types.
const (
	TypeAgent   = "agent"
	TypeCommand = "command"
	TypeOutput  = "output"
)

// OutputChunk is a single piece of command output.
type OutputChunk struct {
	Seq       uint64    `json:"seq"`
	Stream    string    `json:"stream"`
	Data      []byte    `json:"-"`
	CreatedAt time.Time `json:"created_at"`
}

// Event describes a state change. Only the fields relevant to Type are set.
type Event struct {
	Type      string       `json:"type"`
	AgentID   string       `json:"agent_id,omitempty"`
	CommandID string       `json:"command_id,omitempty"`
	TargetID  string       `json:"target_id,omitempty"`
	Status    string       `json:"status,omitempty"`
	Chunk     *OutputChunk `json:"-"`
	At        time.Time    `json:"at"`
}

// Publisher publishes events. A nil Publisher is valid and drops everything.
type Publisher interface {
	Publish(Event)
}

// Subscription receives events until Close is called.
type Subscription struct {
	C <-chan Event

	broker *Broker
	id     uint64
	ch     chan Event
	lagged atomic.Bool
}

// Lagged reports (and clears) whether events were dropped because the
// subscriber did not keep up. Callers should resynchronise from the store.
func (s *Subscription) Lagged() bool {
	return s.lagged.Swap(false)
}

// Close unsubscribes. It is safe to call more than once.
func (s *Subscription) Close() {
	s.broker.unsubscribe(s.id)
}

// Broker fans events out to subscribers without ever blocking publishers.
type Broker struct {
	mu     sync.RWMutex
	nextID uint64
	subs   map[uint64]*Subscription
	closed bool
}

// NewBroker creates an empty broker.
func NewBroker() *Broker {
	return &Broker{subs: make(map[uint64]*Subscription)}
}

// Subscribe registers a subscriber with the given channel buffer size.
func (b *Broker) Subscribe(buffer int) *Subscription {
	if buffer <= 0 {
		buffer = 64
	}
	ch := make(chan Event, buffer)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextID++
	sub := &Subscription{C: ch, broker: b, id: b.nextID, ch: ch}
	if b.closed {
		close(ch)
		return sub
	}
	b.subs[sub.id] = sub
	return sub
}

// Publish delivers the event to every subscriber whose buffer has room;
// subscribers that are full are flagged as lagged instead of blocking.
func (b *Broker) Publish(event Event) {
	if b == nil {
		return
	}
	if event.At.IsZero() {
		event.At = time.Now().UTC()
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, sub := range b.subs {
		select {
		case sub.ch <- event:
		default:
			sub.lagged.Store(true)
		}
	}
}

// SubscriberCount returns the number of active subscribers.
func (b *Broker) SubscriberCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.subs)
}

// Close disconnects all subscribers.
func (b *Broker) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	for id, sub := range b.subs {
		delete(b.subs, id)
		close(sub.ch)
	}
}

func (b *Broker) unsubscribe(id uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sub, ok := b.subs[id]
	if !ok {
		return
	}
	delete(b.subs, id)
	close(sub.ch)
}
