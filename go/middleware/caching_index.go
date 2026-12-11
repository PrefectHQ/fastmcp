package middleware

import (
	"container/list"
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/prefectlabs/fastmcp-go/store"
)

// indexedKey is one entry the middleware wrote to the store.
type indexedKey struct{ collection, key string }

// entryIndex records writes in order. All collections share one entry
// limit, so eviction and replacement must finish before another write.
type entryIndex struct {
	mu    sync.Mutex
	limit int
	order *list.List
	byKey map[indexedKey]*list.Element
}

func newEntryIndex(limit int) *entryIndex {
	return &entryIndex{limit: limit, order: list.New(), byKey: map[indexedKey]*list.Element{}}
}

// put reserves space before storing the response. When deletion fails,
// retaining the old record keeps later writes from exceeding the limit.
func (x *entryIndex) put(ctx context.Context, st store.Store, k indexedKey, value json.RawMessage, ttl time.Duration) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	entry := x.byKey[k]
	if entry == nil && x.order.Len() >= x.limit {
		oldest := x.order.Front()
		old, _ := oldest.Value.(indexedKey)
		if _, err := st.Delete(ctx, old.collection, old.key); err != nil {
			return err
		}
		x.order.Remove(oldest)
		delete(x.byKey, old)
	}
	if err := st.Put(ctx, k.collection, k.key, value, ttl); err != nil {
		return err
	}
	if entry == nil {
		x.byKey[k] = x.order.PushBack(k)
	} else {
		x.order.MoveToBack(entry)
	}
	return nil
}
