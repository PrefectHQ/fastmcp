// Package storetest checks that an implementation of [store.Store] behaves
// as that package describes. Every store in this module runs it, and so
// can a store written outside it:
//
//	func TestMyStore(t *testing.T) {
//		storetest.Run(t, func(t *testing.T) store.Store { return newMyStore(t) })
//	}
//
// Each check uses collection names of its own, so stores that share a
// backend, such as one Redis database, can run the checks in parallel.
//
// The expiry checks each run in a [testing/synctest] bubble, so they move
// the clock with [time.Sleep] instead of waiting. A store passes them only
// if it decides expiry by the time [time.Now] reports, as every store in
// this module does: Redis's own expiry, for one, is not what Get and Delete
// go by. Run calls open inside the bubble for these checks, and each uses
// its store from one goroutine. A store that holds a network client should
// create the client in open, so that nothing the client makes in one
// bubble is used outside it, which the runtime stops with a fatal error.
// The other checks, including the one that deletes from many goroutines at
// once, run outside any bubble.
package storetest

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prefectlabs/fastmcp-go/store"
)

// Run runs every check as a parallel subtest of t, each against a store
// that open returns. An expiry check calls open inside its synctest bubble.
func Run(t *testing.T, open func(t *testing.T) store.Store) {
	t.Helper()
	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if !c.expiry {
				c.run(checker{t, t.Context(), open(t)})
				return
			}
			synctest.Test(t, func(t *testing.T) {
				c.run(checker{t, t.Context(), open(t)})
			})
		})
	}
}

// deleters is how many goroutines the concurrent delete check runs.
const deleters = 50

// checker is what each check runs with: the test, its context, and the
// store under test.
type checker struct {
	tb  testing.TB
	ctx context.Context
	s   store.Store
}

// checks are what Run runs. An expiry check runs in a synctest bubble.
var checks = []struct {
	name   string
	run    func(c checker)
	expiry bool
}{
	{"GetReportsAMissingKey", getReportsAMissingKey, false},
	{"PutThenGetReturnsTheValue", putThenGetReturnsTheValue, false},
	{"PutReplacesTheValue", putReplacesTheValue, false},
	{"CollectionsAreSeparate", collectionsAreSeparate, false},
	{"DeleteReportsWhetherItRemovedTheKey", deleteReportsWhetherItRemovedTheKey, false},
	{"DeleteReportsAMissingKey", deleteReportsAMissingKey, false},
	{"PutRejectsAValueThatIsNotAnObject", putRejectsAValueThatIsNotAnObject, false},
	{"PutRejectsATTLThatIsNotPositive", putRejectsATTLThatIsNotPositive, false},
	{"PutWithATTLReadsBackBeforeItExpires", putWithATTLReadsBackBeforeItExpires, false},
	{"AnExpiredValueReadsAsMissing", anExpiredValueReadsAsMissing, true},
	{"DeleteOfAnExpiredValueReportsFalse", deleteOfAnExpiredValueReportsFalse, true},
	{"DeleteJustBeforeExpiryReportsTrue", deleteJustBeforeExpiryReportsTrue, true},
	{"NoExpiryKeepsTheValue", noExpiryKeepsTheValue, true},
	{"GetReturnsACopy", getReturnsACopy, false},
	{"AwkwardNamesAreDistinct", awkwardNamesAreDistinct, false},
	{"ConcurrentDeletesHaveOneWinner", concurrentDeletesHaveOneWinner, false},
	{"PutIfAbsentStoresOnlyWhenAbsent", putIfAbsentStoresOnlyWhenAbsent, false},
	{"PutIfAbsentRejectsWhatPutRejects", putIfAbsentRejectsWhatPutRejects, false},
	{"PutIfAbsentReplacesAnExpiredValue", putIfAbsentReplacesAnExpiredValue, true},
	{"ConcurrentPutIfAbsentHasOneWinner", concurrentPutIfAbsentHasOneWinner, false},
	{"PutIfPresentRefreshesOnlyLiveValues", putIfPresentRefreshesOnlyLiveValues, true},
	{"PutIfPresentRejectsWhatPutRejects", putIfPresentRejectsWhatPutRejects, false},
	{"DeleteWinsOverPutIfPresent", deleteWinsOverPutIfPresent, false},
}

func putIfPresentRefreshesOnlyLiveValues(c checker) {
	coll := collection("refresh")
	value := json.RawMessage(`{"v":2}`)
	ok, err := c.s.PutIfPresent(c.ctx, coll, "k", value, time.Minute)
	c.must(err)
	c.expect(!ok, "PutIfPresent created an entry")
	c.must(c.s.Put(c.ctx, coll, "k", json.RawMessage(`{}`), time.Second))
	ok, err = c.s.PutIfPresent(c.ctx, coll, "k", value, time.Minute)
	c.must(err)
	c.expect(ok, "PutIfPresent rejected a live entry")
	time.Sleep(time.Second)
	got, ok, err := c.s.Get(c.ctx, coll, "k")
	c.must(err)
	c.expect(ok && sameJSON(got, string(value)), "after replacement Get returned %s, %v", got, ok)
	time.Sleep(time.Minute)
	ok, err = c.s.PutIfPresent(c.ctx, coll, "k", value, store.NoExpiry)
	c.must(err)
	c.expect(!ok, "PutIfPresent refreshed an expired entry")
}

func putIfPresentRejectsWhatPutRejects(c checker) {
	coll := collection("invalid_replace")
	_, badValue := c.s.PutIfPresent(c.ctx, coll, "k", json.RawMessage(`[]`), store.NoExpiry)
	_, badTTL := c.s.PutIfPresent(c.ctx, coll, "k", json.RawMessage(`{}`), 0)
	c.expect(errors.Is(badValue, store.ErrInvalidValue) && errors.Is(badTTL, store.ErrInvalidTTL), "PutIfPresent returned %v and %v", badValue, badTTL)
}

func deleteWinsOverPutIfPresent(c checker) {
	coll := collection("delete_and_replace")
	value := json.RawMessage(`{}`)
	c.must(c.s.Put(c.ctx, coll, "k", value, store.NoExpiry))
	result := make(chan error, 1)
	go func() {
		_, err := c.s.PutIfPresent(c.ctx, coll, "k", value, store.NoExpiry)
		result <- err
	}()
	deleted, err := c.s.Delete(c.ctx, coll, "k")
	c.must(errors.Join(err, <-result))
	_, ok, err := c.s.Get(c.ctx, coll, "k")
	c.must(err)
	c.expect(deleted && !ok, "Delete returned %v, then Get found the entry: %v", deleted, ok)
}

// collection returns a collection name no other check or run uses.
func collection(name string) string {
	return "storetest_" + name + "_" + rand.Text()
}

func getReportsAMissingKey(c checker) {
	_, ok, err := c.s.Get(c.ctx, collection("missing"), "k")
	c.must(err)
	c.expect(!ok, "Get found a key that was never put")
}

func putThenGetReturnsTheValue(c checker) {
	coll := collection("put")
	c.must(c.s.Put(c.ctx, coll, "k", json.RawMessage(`{"name": "ada", "n": [1, 2]}`), store.NoExpiry))
	got, ok, err := c.s.Get(c.ctx, coll, "k")
	c.must(err)
	c.expect(ok && sameJSON(got, `{"name":"ada","n":[1,2]}`), "Get returned %s, %v after Put", got, ok)
}

func putReplacesTheValue(c checker) {
	coll := collection("replace")
	c.must(c.s.Put(c.ctx, coll, "k", json.RawMessage(`{"v":1}`), store.NoExpiry))
	c.must(c.s.Put(c.ctx, coll, "k", json.RawMessage(`{"v":2}`), store.NoExpiry))
	got, ok, err := c.s.Get(c.ctx, coll, "k")
	c.must(err)
	c.expect(ok && sameJSON(got, `{"v":2}`), "Get returned %s, %v after a second Put", got, ok)
}

func collectionsAreSeparate(c checker) {
	a, b := collection("a"), collection("b")
	c.must(c.s.Put(c.ctx, a, "k", json.RawMessage(`{"in":"a"}`), store.NoExpiry))
	c.must(c.s.Put(c.ctx, b, "k", json.RawMessage(`{"in":"b"}`), store.NoExpiry))
	gotA, _, errA := c.s.Get(c.ctx, a, "k")
	gotB, _, errB := c.s.Get(c.ctx, b, "k")
	c.must(errors.Join(errA, errB))
	c.expect(sameJSON(gotA, `{"in":"a"}`) && sameJSON(gotB, `{"in":"b"}`), "the same key in two collections read %s and %s", gotA, gotB)
}

func deleteReportsWhetherItRemovedTheKey(c checker) {
	coll := collection("delete")
	c.must(c.s.Put(c.ctx, coll, "k", json.RawMessage(`{}`), store.NoExpiry))
	first, err1 := c.s.Delete(c.ctx, coll, "k")
	second, err2 := c.s.Delete(c.ctx, coll, "k")
	_, ok, err3 := c.s.Get(c.ctx, coll, "k")
	c.must(errors.Join(err1, err2, err3))
	c.expect(first && !second && !ok, "two Deletes reported %v and %v, and Get then found the key: %v", first, second, ok)
}

func deleteReportsAMissingKey(c checker) {
	removed, err := c.s.Delete(c.ctx, collection("delete_missing"), "k")
	c.must(err)
	c.expect(!removed, "Delete of a key that was never put reported true")
}

func putRejectsAValueThatIsNotAnObject(c checker) {
	coll := collection("not_object")
	for _, v := range []string{`[]`, `"text"`, `1`, `null`, `{`, ``} {
		err := c.s.Put(c.ctx, coll, "k", json.RawMessage(v), store.NoExpiry)
		c.expect(errors.Is(err, store.ErrInvalidValue), "Put of %q returned %v, want store.ErrInvalidValue", v, err)
	}
}

func putRejectsATTLThatIsNotPositive(c checker) {
	for _, ttl := range []time.Duration{0, -time.Second} {
		err := c.s.Put(c.ctx, collection("ttl"), "k", json.RawMessage(`{}`), ttl)
		c.expect(errors.Is(err, store.ErrInvalidTTL), "Put with a TTL of %v returned %v, want store.ErrInvalidTTL", ttl, err)
	}
}

func putWithATTLReadsBackBeforeItExpires(c checker) {
	coll := collection("ttl")
	c.must(c.s.Put(c.ctx, coll, "k", json.RawMessage(`{"v":1}`), time.Hour))
	got, ok, err := c.s.Get(c.ctx, coll, "k")
	c.must(err)
	c.expect(ok && sameJSON(got, `{"v":1}`), "Get returned %s, %v for a value with an hour left", got, ok)
}

func anExpiredValueReadsAsMissing(c checker) {
	coll := collection("expired")
	c.must(c.s.Put(c.ctx, coll, "k", json.RawMessage(`{}`), time.Second))
	time.Sleep(time.Second)
	_, ok, err := c.s.Get(c.ctx, coll, "k")
	c.must(err)
	c.expect(!ok, "Get found a value whose TTL has passed")
}

// deleteOfAnExpiredValueReportsFalse uses a TTL under a second, which a
// store that rounds TTLs to whole seconds would keep for longer.
func deleteOfAnExpiredValueReportsFalse(c checker) {
	coll := collection("expired_delete")
	c.must(c.s.Put(c.ctx, coll, "k", json.RawMessage(`{}`), 300*time.Millisecond))
	time.Sleep(300 * time.Millisecond)
	removed, err := c.s.Delete(c.ctx, coll, "k")
	_, ok, getErr := c.s.Get(c.ctx, coll, "k")
	c.must(errors.Join(err, getErr))
	c.expect(!removed && !ok, "for a value whose TTL has passed, Delete reported %v and Get then found it: %v", removed, ok)
}

func deleteJustBeforeExpiryReportsTrue(c checker) {
	coll := collection("live_delete")
	c.must(c.s.Put(c.ctx, coll, "k", json.RawMessage(`{}`), time.Second))
	time.Sleep(time.Second - time.Millisecond)
	removed, err := c.s.Delete(c.ctx, coll, "k")
	c.must(err)
	c.expect(removed, "Delete of a value with a millisecond left reported false")
}

func noExpiryKeepsTheValue(c checker) {
	coll := collection("no_expiry")
	c.must(c.s.Put(c.ctx, coll, "k", json.RawMessage(`{}`), store.NoExpiry))
	time.Sleep(100 * 365 * 24 * time.Hour)
	_, ok, err := c.s.Get(c.ctx, coll, "k")
	c.must(err)
	c.expect(ok, "a value stored with store.NoExpiry was gone a century later")
}

func getReturnsACopy(c checker) {
	coll := collection("copy")
	value := json.RawMessage(`{"v":1}`)
	c.must(c.s.Put(c.ctx, coll, "k", value, store.NoExpiry))
	copy(value, `{"v":2}`)
	got, _, err := c.s.Get(c.ctx, coll, "k")
	c.must(err)
	copy(got, `{"v":3}`)
	again, _, err := c.s.Get(c.ctx, coll, "k")
	c.must(err)
	c.expect(sameJSON(again, `{"v":1}`), "changing the bytes passed to Put or returned by Get changed the stored value to %s", again)
}

// awkwardKeys are keys that a file store must sanitize, including two that
// sanitize to the same characters and differ only in their hash.
var awkwardKeys = []string{
	"https://claude.ai/oauth/claude-code-client-metadata",
	"../../etc/passwd",
	"a b",
	"a/b",
	"ключ",
	"",
	"S_looks_sanitized",
	strings.Repeat("long", 100),
}

func awkwardNamesAreDistinct(c checker) {
	collections := []string{collection("plain"), collection("mcp-oauth-proxy-clients") + "/.."}
	for _, coll := range collections {
		for i, k := range awkwardKeys {
			c.must(c.s.Put(c.ctx, coll, k, json.RawMessage(`{"i":`+string(rune('0'+i))+`}`), store.NoExpiry))
		}
	}
	for _, coll := range collections {
		for i, k := range awkwardKeys {
			got, ok, err := c.s.Get(c.ctx, coll, k)
			c.must(err)
			c.expect(ok && sameJSON(got, `{"i":`+string(rune('0'+i))+`}`), "collection %q key %q read %s, %v", coll, k, got, ok)
		}
	}
}

func concurrentDeletesHaveOneWinner(c checker) {
	coll := collection("race")
	c.must(c.s.Put(c.ctx, coll, "code", json.RawMessage(`{}`), store.NoExpiry))
	var wins atomic.Int32
	errs := make([]error, deleters)
	var wg sync.WaitGroup
	for i := range deleters {
		wg.Go(func() {
			removed, err := c.s.Delete(c.ctx, coll, "code")
			errs[i] = err
			if removed {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	c.must(errors.Join(errs...))
	c.expect(wins.Load() == 1, "%d of %d concurrent Deletes reported true, want 1", wins.Load(), deleters)
}

func putIfAbsentStoresOnlyWhenAbsent(c checker) {
	coll := collection("put_if_absent")
	first, err := c.s.PutIfAbsent(c.ctx, coll, "k", json.RawMessage(`{"v":1}`), store.NoExpiry)
	c.must(err)
	second, err := c.s.PutIfAbsent(c.ctx, coll, "k", json.RawMessage(`{"v":2}`), store.NoExpiry)
	c.must(err)
	got, _, err := c.s.Get(c.ctx, coll, "k")
	c.must(err)
	c.expect(first && !second && sameJSON(got, `{"v":1}`), "PutIfAbsent reported %v then %v, and Get read %s", first, second, got)
}

func putIfAbsentRejectsWhatPutRejects(c checker) {
	coll := collection("put_if_absent_invalid")
	_, notObject := c.s.PutIfAbsent(c.ctx, coll, "k", json.RawMessage(`[1]`), store.NoExpiry)
	_, noTTL := c.s.PutIfAbsent(c.ctx, coll, "k", json.RawMessage(`{}`), 0)
	c.expect(errors.Is(notObject, store.ErrInvalidValue) && errors.Is(noTTL, store.ErrInvalidTTL), "PutIfAbsent returned %v and %v", notObject, noTTL)
}

func putIfAbsentReplacesAnExpiredValue(c checker) {
	coll := collection("put_if_absent_expired")
	c.must(c.s.Put(c.ctx, coll, "k", json.RawMessage(`{"v":1}`), time.Second))
	time.Sleep(time.Second)
	stored, err := c.s.PutIfAbsent(c.ctx, coll, "k", json.RawMessage(`{"v":2}`), time.Hour)
	c.must(err)
	got, ok, err := c.s.Get(c.ctx, coll, "k")
	c.must(err)
	c.expect(stored && ok && sameJSON(got, `{"v":2}`), "over an expired value, PutIfAbsent reported %v, and Get read %s, %v", stored, got, ok)
}

func concurrentPutIfAbsentHasOneWinner(c checker) {
	coll := collection("put_if_absent_race")
	var wins atomic.Int32
	errs := make([]error, deleters)
	var wg sync.WaitGroup
	for i := range deleters {
		wg.Go(func() {
			stored, err := c.s.PutIfAbsent(c.ctx, coll, "jti", json.RawMessage(`{}`), time.Hour)
			errs[i] = err
			if stored {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	c.must(errors.Join(errs...))
	c.expect(wins.Load() == 1, "%d of %d concurrent PutIfAbsents reported true, want 1", wins.Load(), deleters)
}

// must stops the check when err is not nil.
func (c checker) must(err error) {
	c.tb.Helper()
	if err != nil {
		c.tb.Fatalf("storetest: %v", err)
	}
}

// expect fails the check with the message when ok is false.
func (c checker) expect(ok bool, format string, args ...any) {
	c.tb.Helper()
	if !ok {
		c.tb.Errorf("storetest: "+format, args...)
	}
}

// sameJSON reports whether got holds the same JSON value as want, whatever
// its spacing and key order.
func sameJSON(got json.RawMessage, want string) bool {
	var g, w any
	return json.Unmarshal(got, &g) == nil && json.Unmarshal([]byte(want), &w) == nil && reflect.DeepEqual(g, w)
}
