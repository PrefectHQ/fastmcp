package fastmcp

import (
	"slices"
	"sync"
)

// changeSet names the component lists that changed, as a bit set, so that
// one value can name several lists.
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

// changeBus tells listeners which component lists changed. It is the seam
// that list-changed notifications and mounted servers read.
type changeBus struct {
	mu        sync.Mutex
	listeners []func(set changeSet, hops int)
}

func newChangeBus() *changeBus { return &changeBus{} }

// publish records that the lists in set changed.
func (b *changeBus) publish(set changeSet) { b.publishAt(set, 0) }

// publishAt records that the lists in set changed, after the change has
// been forwarded hops times from the server it happened on. An empty set
// is a change to response contents or middleware, which invalidates cached
// responses on mounted parents without changing any component list.
func (b *changeBus) publishAt(set changeSet, hops int) {
	b.mu.Lock()
	listeners := slices.Clone(b.listeners)
	b.mu.Unlock()
	for _, l := range listeners {
		l(set, hops)
	}
}

// listen registers l to run in the publisher's goroutine each time
// something is published, so l must be cheap.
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
