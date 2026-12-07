// SPDX-License-Identifier: EUPL-1.2

package live

import (
	"testing"

	"github.com/alvenia-am/alvenia/internal/meta"
)

func TestTheHubHandsEachEventToEverySubscriber(t *testing.T) {
	hub := NewHub()
	a, stopA := hub.Subscribe()
	b, stopB := hub.Subscribe()
	defer stopB()
	e := meta.AssetEvent{RepositoryID: 1, Repository: "r", Path: "f", Size: 3}
	hub.Publish(e)
	if got := <-a; got != e {
		t.Errorf("a got %+v", got)
	}
	if got := <-b; got != e {
		t.Errorf("b got %+v", got)
	}
	stopA()
	stopA()
	if _, open := <-a; open {
		t.Error("an ended subscription is still open")
	}
	hub.Publish(e)
	if got := <-b; got != e {
		t.Error("ending one subscription stopped another")
	}
}

func TestASlowSubscriberLosesEventsWithoutBlockingThePublisher(t *testing.T) {
	hub := NewHub()
	slow, stop := hub.Subscribe()
	defer stop()
	for i := range subscriberBuffer + 10 {
		hub.Publish(meta.AssetEvent{RepositoryID: int64(i)})
	}
	if len(slow) != subscriberBuffer {
		t.Errorf("%d events queued, want the %d the buffer holds", len(slow), subscriberBuffer)
	}
	if first := <-slow; first.RepositoryID != 0 {
		t.Errorf("the oldest events were dropped instead of the newest: first is %d", first.RepositoryID)
	}
}

func TestAClosedHubEndsAndRefusesSubscriptions(t *testing.T) {
	hub := NewHub()
	before, stop := hub.Subscribe()
	hub.Close()
	if _, open := <-before; open {
		t.Error("a subscription survived the hub")
	}
	stop()
	after, _ := hub.Subscribe()
	if _, open := <-after; open {
		t.Error("a closed hub accepted a subscription")
	}
	hub.Publish(meta.AssetEvent{})
}
