package fastmcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prefectlabs/fastmcp-go/internal/must"
	"github.com/prefectlabs/fastmcp-go/store"
)

func quotaRequest(t *testing.T, st store.Store) context.Context {
	t.Helper()
	return inRequest(t, New("shop", WithSessionStore(st), WithSessionTTL(time.Minute), WithMaxCallerSessions(1)), nil)
}

func expectQuotaFull(ctx context.Context, t *testing.T) {
	t.Helper()
	id, err := CreateSession(ctx)
	if err == nil || !strings.Contains(err.Error(), "WithMaxCallerSessions") {
		t.Fatalf("wanted one-session limit, got %q and %v", id, err)
	}
}

func TestSessionQuotaTracksRenewalsAcrossReplicas(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		st := store.NewMemory()
		first, second := quotaRequest(t, st), quotaRequest(t, st)
		id := must.Value(CreateSession(first))
		session := must.Value(GetSession(second, id))
		time.Sleep(40 * time.Second)
		must.OK(session.Set(second, "fact", "renewed"))
		time.Sleep(40 * time.Second)
		_ = must.Value(GetSession(first, id))
		expectQuotaFull(first, t)
		time.Sleep(20 * time.Second)
		if _, found, err := st.Get(first, sessionIndexCollection, "anon"); found || err != nil {
			t.Fatalf("index after expiry: found %t, error %v", found, err)
		}
		_ = must.Value(CreateSession(first))
	})
}

type delayedSessionWrite struct{ store.Store }

func (st delayedSessionWrite) Put(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) error {
	if collection == stateCollection {
		time.Sleep(2 * time.Minute)
	}
	return st.Store.Put(ctx, collection, key, value, ttl)
}

func TestSessionQuotaIncludesTimeSpentCreatingState(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := quotaRequest(t, delayedSessionWrite{store.NewMemory()})
		id := must.Value(CreateSession(ctx))
		time.Sleep(40 * time.Second)
		_ = must.Value(GetSession(ctx, id))
		expectQuotaFull(ctx, t)
	})
}

func TestSessionQuotaRejectsAStaleWriterAfterReplacement(t *testing.T) {
	t.Parallel()
	ctx := quotaRequest(t, store.NewMemory())
	id := must.Value(CreateSession(ctx))
	stale := must.Value(GetSession(ctx, id))
	must.OK(EndSession(ctx, id))
	replacement := must.Value(CreateSession(ctx))
	if err := stale.Set(ctx, "fact", "stale"); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("stale Set returned %v", err)
	}
	_ = must.Value(GetSession(ctx, replacement))
	expectQuotaFull(ctx, t)
}

type beforeSessionChange struct {
	store.Store
	change func()
}

func (st beforeSessionChange) PutIfPresent(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) (bool, error) {
	st.change()
	return st.Store.PutIfPresent(ctx, collection, key, value, ttl)
}

func TestSessionQuotaPreservesAReplacementDuringAWrite(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	first := quotaRequest(t, st)
	id := must.Value(CreateSession(first))
	second := quotaRequest(t, beforeSessionChange{st, func() {
		must.OK(EndSession(first, id))
		_ = must.Value(CreateSession(first))
	}})
	session := must.Value(GetSession(second, id))
	if err := session.Set(second, "fact", "late"); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("late Set returned %v", err)
	}
	expectQuotaFull(first, t)
}

func TestSessionQuotaAdoptsAnUnindexedSession(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	unlimited := inRequest(t, New("shop", WithSessionStore(st), WithMaxCallerSessions(0)), nil)
	id := must.Value(CreateSession(unlimited))
	ctx := quotaRequest(t, st)
	session := must.Value(GetSession(ctx, id))
	must.OK(session.Set(ctx, "fact", "counted"))
	expectQuotaFull(ctx, t)
}

type failQuotaExpiry struct{ store.Store }

func (st failQuotaExpiry) Put(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) error {
	if collection == sessionIndexCollection && ttl != store.NoExpiry {
		return errStore
	}
	return st.Store.Put(ctx, collection, key, value, ttl)
}

func TestSessionQuotaKeepsCommittedSessionsAfterCleanupFails(t *testing.T) {
	t.Parallel()
	ctx := quotaRequest(t, failQuotaExpiry{store.NewMemory()})
	id := must.Value(CreateSession(ctx))
	session := must.Value(GetSession(ctx, id))
	must.OK(session.Set(ctx, "fact", "counted"))
	expectQuotaFull(ctx, t)
	must.OK(EndSession(ctx, id))
	_ = must.Value(CreateSession(ctx))
}

func TestSessionQuotaStopsAWriteWhenAdmissionFails(t *testing.T) {
	t.Parallel()
	for name, fault := range map[string]func(*faultyStore){
		"read index":    func(st *faultyStore) { st.failGet = true },
		"check session": func(st *faultyStore) { st.failStateGet = true },
		"reserve slot":  func(st *faultyStore) { st.failPut = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := &faultyStore{Memory: store.NewMemory()}
			unlimited := inRequest(t, New("shop", WithSessionStore(st.Memory), WithMaxCallerSessions(0)), nil)
			id := must.Value(CreateSession(unlimited))
			writer := &afterSessionRead{Store: st}
			ctx := quotaRequest(t, writer)
			session := must.Value(GetSession(ctx, id))
			writer.after = func() { fault(st) }

			err := session.Set(ctx, "fact", "rejected")
			original := must.Value(GetSession(unlimited, id))
			_, found, readErr := original.Get(unlimited, "fact")
			if !errors.Is(err, errStore) || found || readErr != nil {
				t.Fatalf("write returned %v, found %t, read returned %v", err, found, readErr)
			}
		})
	}
}

func TestSessionQuotaStopsCreationWhenTrimmingFails(t *testing.T) {
	t.Parallel()
	st := &faultyStore{Memory: store.NewMemory()}
	writer := &afterSessionRead{Store: st}
	ctx := quotaRequest(t, writer)
	_ = must.Value(CreateSession(ctx))
	writer.after = func() { st.failStateGet = true }
	if _, err := CreateSession(ctx); !errors.Is(err, errStore) {
		t.Fatalf("CreateSession returned %v", err)
	}
}

func TestSessionQuotaPreservesAnUnreadableIndex(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]string{
		"wrong type": `{"ids":"bad"}`,
		"missing":    `{}`,
		"null":       `{"ids":null}`,
		"null ID":    `{"ids":[null]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := store.NewMemory()
			ctx := quotaRequest(t, st)
			id := must.Value(CreateSession(ctx))
			must.OK(st.Put(ctx, sessionIndexCollection, "anon", json.RawMessage(value), time.Minute))

			_, createErr := CreateSession(ctx)
			session := must.Value(GetSession(ctx, id))
			writeErr := session.Set(ctx, "fact", "change")
			raw, _, readErr := st.Get(ctx, sessionIndexCollection, "anon")
			if createErr == nil || writeErr == nil || readErr != nil || string(raw) != value {
				t.Fatalf("create %v, update %v, read %v, index %s", createErr, writeErr, readErr, raw)
			}
		})
	}
}
