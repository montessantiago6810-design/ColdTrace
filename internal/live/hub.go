// Package live fans change notices out to the dashboard's Server-Sent
// Events streams.
//
// A notice says only that something changed ("alert 7f… changed in org
// X"); it never carries the data itself. Clients refetch what they show
// through the normal, permission-checked REST routes, so a stream cannot
// leak more than the caller could already read. Notices are best effort:
// when one may have been lost (the database listener reconnected, or a
// slow subscriber's queue overflowed) the subscriber gets a resync notice
// and refetches everything.
package live

import (
	"sync"

	"github.com/google/uuid"
)

// Kind names what changed.
type Kind string

// Notice kinds. KindResync means "notices may have been lost: refetch".
const (
	KindAlert    Kind = "alert"
	KindShipment Kind = "shipment"
	KindCase     Kind = "case"
	KindResync   Kind = "resync"
)

// Valid reports whether k is a kind sent by the database triggers.
func (k Kind) Valid() bool {
	return k == KindAlert || k == KindShipment || k == KindCase
}

// Notice is one change in one organization. ID is empty for resync.
type Notice struct {
	OrgID uuid.UUID `json:"-"`
	Kind  Kind      `json:"kind"`
	ID    uuid.UUID `json:"id"`
}

// DefaultQueue is how many notices a subscriber may have pending before
// they are replaced by one resync notice.
const DefaultQueue = 64

// Hub delivers notices to the subscribers of their organization. It is
// safe for concurrent use.
type Hub struct {
	mu    sync.Mutex
	subs  map[uuid.UUID]map[*Subscription]struct{}
	queue int
}

// NewHub returns a hub whose subscribers hold up to queue pending notices
// (DefaultQueue if queue < 1).
func NewHub(queue int) *Hub {
	if queue < 1 {
		queue = DefaultQueue
	}
	return &Hub{subs: map[uuid.UUID]map[*Subscription]struct{}{}, queue: queue}
}

// Subscription receives the notices of one organization. Read Ready, then
// call Drain; call Close when done.
type Subscription struct {
	hub   *Hub
	org   uuid.UUID
	ready chan struct{}

	mu      sync.Mutex
	pending []Notice
	resync  bool
	closed  bool
}

// Subscribe registers a subscriber for org.
func (h *Hub) Subscribe(org uuid.UUID) *Subscription {
	s := &Subscription{hub: h, org: org, ready: make(chan struct{}, 1)}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs[org] == nil {
		h.subs[org] = map[*Subscription]struct{}{}
	}
	h.subs[org][s] = struct{}{}
	return s
}

// Subscribers returns the number of open subscriptions (all orgs).
func (h *Hub) Subscribers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, set := range h.subs {
		n += len(set)
	}
	return n
}

// Publish queues n for every subscriber of n.OrgID. It never blocks.
func (h *Hub) Publish(n Notice) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs[n.OrgID] {
		s.push(n, h.queue)
	}
}

// Resync tells every subscriber of every organization to refetch.
func (h *Hub) Resync() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, set := range h.subs {
		for s := range set {
			s.markResync()
		}
	}
}

// Ready is signaled when notices are waiting.
func (s *Subscription) Ready() <-chan struct{} { return s.ready }

// Drain returns the waiting notices, oldest first. After an overflow or a
// hub resync it returns a single resync notice instead.
func (s *Subscription) Drain() []Notice {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resync {
		s.resync = false
		s.pending = nil
		return []Notice{{OrgID: s.org, Kind: KindResync}}
	}
	out := s.pending
	s.pending = nil
	return out
}

// Close unregisters the subscription. It is safe to call twice.
func (s *Subscription) Close() {
	s.hub.mu.Lock()
	if set := s.hub.subs[s.org]; set != nil {
		delete(set, s)
		if len(set) == 0 {
			delete(s.hub.subs, s.org)
		}
	}
	s.hub.mu.Unlock()
	s.mu.Lock()
	s.closed = true
	s.pending = nil
	s.mu.Unlock()
}

func (s *Subscription) push(n Notice, limit int) {
	s.mu.Lock()
	switch {
	case s.closed:
	case s.resync:
		// A refetch is already due; it will cover this change too.
	case len(s.pending) >= limit:
		s.pending = nil
		s.resync = true
	default:
		// The same change twice in a row tells the client nothing new.
		if k := len(s.pending); k == 0 || s.pending[k-1] != n {
			s.pending = append(s.pending, n)
		}
	}
	s.mu.Unlock()
	s.signal()
}

func (s *Subscription) markResync() {
	s.mu.Lock()
	if !s.closed {
		s.resync = true
		s.pending = nil
	}
	s.mu.Unlock()
	s.signal()
}

func (s *Subscription) signal() {
	select {
	case s.ready <- struct{}{}:
	default:
	}
}
