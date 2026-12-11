package fastmcp

import (
	"slices"
	"sync"
	"sync/atomic"
)

// changeSet names the component lists that changed, as a bit set, so that
// any number of changes between two reads merge into one value.
type changeSet uint32

const (
	toolsChanged changeSet = 1 << iota
	resourcesChanged
	promptsChanged

	everythingChanged = toolsChanged | resourcesChanged | promptsChanged
)

// changeKinds maps the kind a component is registered under to the list it
// appears in.
var changeKinds = map[string]changeSet{
	"tool":              toolsChanged,
	"resource":          resourcesChanged,
	"resource template": resourcesChanged,
	"skill":             resourcesChanged,
	"prompt":            promptsChanged,
}

// changeBus tells subscribers which component lists changed. It is the
// seam that list-changed notifications and mounted servers read.
//
// A subscriber never lags: publish merges the change into each
// subscriber's pending set and signals it without blocking, so a slow
// reader sees one signal for many changes and reads their union. That is
// the same answer a lagged broadcast receiver gives ("everything may have
// changed"), but without losing which lists did not change.
type changeBus struct {
	mu        sync.Mutex
	subs      map[*changeSubscription]struct{}
	listeners []func(set changeSet, hops int)
}

func newChangeBus() *changeBus {
	return &changeBus{subs: map[*changeSubscription]struct{}{}}
}

// publish records that the lists in set changed.
func (b *changeBus) publish(set changeSet) { b.publishAt(set, 0) }

// publishAt records that the lists in set changed, after the change has
// been forwarded hops times from the server it happened on.
func (b *changeBus) publishAt(set changeSet, hops int) {
	b.mu.Lock()
	// A change to response contents or middleware invalidates cached
	// responses on mounted parents without changing any component list.
	if set != 0 {
		for sub := range b.subs {
			sub.pending.Or(uint32(set))
			select {
			case sub.signal <- struct{}{}:
			default:
			}
		}
	}
	listeners := slices.Clone(b.listeners)
	b.mu.Unlock()
	for _, l := range listeners {
		l(set, hops)
	}
}

// listen registers l to run in the publisher's goroutine, after the
// subscribers have their change, each time something is published. Unlike
// a subscriber, a listener needs no goroutine or close, so it suits work
// that is cheap and must not outlive the server.
func (b *changeBus) listen(l func(changeSet)) {
	b.relay(func(set changeSet, _ int) { l(set) })
}

// relay registers l as listen does, and also passes it the number of
// times the change has been forwarded, for a listener that forwards it.
func (b *changeBus) relay(l func(set changeSet, hops int)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.listeners = append(b.listeners, l)
}

// subscribe returns a subscription that receives every change published
// from now until it is closed.
func (b *changeBus) subscribe() *changeSubscription {
	sub := &changeSubscription{bus: b, signal: make(chan struct{}, 1)}
	b.mu.Lock()
	b.subs[sub] = struct{}{}
	b.mu.Unlock()
	return sub
}

// changeSubscription is one subscriber's view of a changeBus.
type changeSubscription struct {
	bus     *changeBus
	signal  chan struct{}
	pending atomic.Uint32
}

// ready returns a channel that receives a value when changes are pending.
func (s *changeSubscription) ready() <-chan struct{} { return s.signal }

// take returns the changes published since the last take, and clears them.
func (s *changeSubscription) take() changeSet { return changeSet(s.pending.Swap(0)) }

// close stops the subscription. Changes published after it returns are
// not recorded.
func (s *changeSubscription) close() {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	delete(s.bus.subs, s)
}
