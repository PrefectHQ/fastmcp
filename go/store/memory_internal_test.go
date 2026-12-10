package store

import (
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"
)

func TestMemoryPutDropsExpiredValuesNobodyReads(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := NewMemory()
		for _, k := range []string{"a", "b", "c"} {
			if err := m.Put(t.Context(), "c", k, json.RawMessage(`{}`), time.Minute); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(time.Minute)
		for _, k := range []string{"d", "e", "f"} {
			if err := m.Put(t.Context(), "c", k, json.RawMessage(`{}`), NoExpiry); err != nil {
				t.Fatal(err)
			}
		}

		if len(m.entries) != 3 {
			t.Errorf("the map holds %d entries, want the 3 that have not expired", len(m.entries))
		}
	})
}
