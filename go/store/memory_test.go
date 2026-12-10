package store_test

import (
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prefectlabs/fastmcp-go/store"
	"github.com/prefectlabs/fastmcp-go/store/storetest"
)

func TestMemory(t *testing.T) {
	t.Parallel()
	storetest.Run(t, func(*testing.T) store.Store { return store.NewMemory() })
}

func TestMemoryExpiresValues(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := store.NewMemory()
		if err := m.Put(t.Context(), "c", "k", json.RawMessage(`{}`), time.Minute); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)

		_, ok, err := m.Get(t.Context(), "c", "k")
		removed, derr := m.Delete(t.Context(), "c", "k")

		if ok || removed || err != nil || derr != nil {
			t.Errorf("Get found an expired value: %v, %v; Delete removed it: %v, %v", ok, err, removed, derr)
		}
	})
}

func TestMemoryDeleteReportsAnExpiredValueAsGone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := store.NewMemory()
		if err := m.Put(t.Context(), "c", "k", json.RawMessage(`{}`), time.Minute); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)

		removed, err := m.Delete(t.Context(), "c", "k")

		if removed || err != nil {
			t.Errorf("got %v, %v", removed, err)
		}
	})
}
