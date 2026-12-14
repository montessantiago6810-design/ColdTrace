package live

import (
	"sync"
	"testing"

	"github.com/google/uuid"
)

func TestPublishReachesOnlyTheOrganization(t *testing.T) {
	h := NewHub(0)
	orgA, orgB := uuid.New(), uuid.New()
	a := h.Subscribe(orgA)
	b := h.Subscribe(orgB)
	defer a.Close()
	defer b.Close()

	id := uuid.New()
	h.Publish(Notice{OrgID: orgA, Kind: KindAlert, ID: id})

	select {
	case <-a.Ready():
	default:
		t.Fatal("subscriber of org A not signaled")
	}
	got := a.Drain()
	if len(got) != 1 || got[0].Kind != KindAlert || got[0].ID != id {
		t.Fatalf("org A drained %+v", got)
	}
	select {
	case <-b.Ready():
		t.Fatal("subscriber of org B signaled for org A's notice")
	default:
	}
	if got := b.Drain(); len(got) != 0 {
		t.Fatalf("org B drained %+v", got)
	}
}

func TestRepeatedNoticeIsQueuedOnce(t *testing.T) {
	h := NewHub(0)
	org := uuid.New()
	s := h.Subscribe(org)
	defer s.Close()
	n := Notice{OrgID: org, Kind: KindShipment, ID: uuid.New()}
	h.Publish(n)
	h.Publish(n)
	other := Notice{OrgID: org, Kind: KindAlert, ID: uuid.New()}
	h.Publish(other)
	h.Publish(n)
	got := s.Drain()
	if len(got) != 3 || got[0] != n || got[1] != other || got[2] != n {
		t.Fatalf("drained %+v", got)
	}
}

func TestOverflowBecomesOneResync(t *testing.T) {
	h := NewHub(3)
	org := uuid.New()
	s := h.Subscribe(org)
	defer s.Close()
	for range 10 {
		h.Publish(Notice{OrgID: org, Kind: KindAlert, ID: uuid.New()})
	}
	got := s.Drain()
	if len(got) != 1 || got[0].Kind != KindResync || got[0].ID != uuid.Nil {
		t.Fatalf("drained %+v, want one resync", got)
	}
	// After the resync, notices queue normally again.
	id := uuid.New()
	h.Publish(Notice{OrgID: org, Kind: KindCase, ID: id})
	if got := s.Drain(); len(got) != 1 || got[0].ID != id {
		t.Fatalf("after resync drained %+v", got)
	}
}

func TestHubResyncReachesEveryOrganization(t *testing.T) {
	h := NewHub(0)
	a := h.Subscribe(uuid.New())
	b := h.Subscribe(uuid.New())
	defer a.Close()
	defer b.Close()
	h.Publish(Notice{OrgID: a.org, Kind: KindAlert, ID: uuid.New()})
	h.Resync()
	for _, s := range []*Subscription{a, b} {
		if got := s.Drain(); len(got) != 1 || got[0].Kind != KindResync {
			t.Fatalf("drained %+v, want one resync", got)
		}
	}
}

func TestCloseUnregisters(t *testing.T) {
	h := NewHub(0)
	org := uuid.New()
	s := h.Subscribe(org)
	if h.Subscribers() != 1 {
		t.Fatalf("subscribers = %d", h.Subscribers())
	}
	s.Close()
	s.Close()
	if h.Subscribers() != 0 {
		t.Fatalf("subscribers after close = %d", h.Subscribers())
	}
	h.Publish(Notice{OrgID: org, Kind: KindAlert, ID: uuid.New()})
	if got := s.Drain(); len(got) != 0 {
		t.Fatalf("closed subscription drained %+v", got)
	}
}

func TestConcurrentPublishAndDrain(t *testing.T) {
	h := NewHub(8)
	org := uuid.New()
	s := h.Subscribe(org)
	defer s.Close()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 500 {
				h.Publish(Notice{OrgID: org, Kind: KindAlert, ID: uuid.New()})
			}
		})
	}
	finished := stop(&wg)
	done := make(chan struct{})
	received := 0
	go func() {
		defer close(done)
		for {
			select {
			case <-s.Ready():
				received += len(s.Drain())
			case <-finished:
				received += len(s.Drain())
				return
			}
		}
	}()
	<-done
	if received == 0 {
		t.Fatal("nothing received")
	}
}

// stop returns a channel closed when wg is done.
func stop(wg *sync.WaitGroup) <-chan struct{} {
	ch := make(chan struct{})
	go func() { wg.Wait(); close(ch) }()
	return ch
}
