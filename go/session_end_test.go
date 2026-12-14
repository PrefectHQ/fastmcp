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

// afterSessionRead runs another request after a read has taken its snapshot.
type afterSessionRead struct {
	store.Store
	after func()
}

func (r *afterSessionRead) Get(ctx context.Context, collection, key string) (json.RawMessage, bool, error) {
	v, ok, err := r.Store.Get(ctx, collection, key)
	if r.after != nil {
		after := r.after
		r.after = nil
		after()
	}
	return v, ok, err
}

func TestEndSessionWinsAgainstAnOverlappingChange(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(context.Context, *SessionState) error{
		"set":    setFact,
		"delete": deleteFact,
		"clear":  clearAll,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			shared := store.NewMemory()
			writer := &afterSessionRead{Store: shared}
			ctx := inRequest(t, New("writer", WithSessionStore(writer)), nil)
			other := inRequest(t, New("other", WithSessionStore(shared)), nil)
			id := must.Value(CreateSession(ctx))
			session := must.Value(GetSession(ctx, id))
			must.OK(session.Set(ctx, "fact", "before"))
			writer.after = func() { must.OK(EndSession(other, id)) }

			writeErr := change(ctx, session)
			_, lookupErr := GetSession(other, id)

			if !errors.Is(writeErr, ErrInvalidSession) || !errors.Is(lookupErr, ErrInvalidSession) {
				t.Fatalf("change returned %v, lookup returned %v", writeErr, lookupErr)
			}
		})
	}
}

func TestARejectedWriteLeavesACreatedSessionIntact(t *testing.T) {
	t.Parallel()
	ctx := inRequest(t, New("shop", WithMaxSessionSize(256)), nil)
	id := must.Value(CreateSession(ctx))
	session := must.Value(GetSession(ctx, id))
	writeErr := session.Set(ctx, "large", strings.Repeat("x", 256))
	reopened := must.Value(GetSession(ctx, id))
	_, found, readErr := reopened.Get(ctx, "large")
	if writeErr == nil || found || readErr != nil {
		t.Fatalf("write returned %v, found %t, read returned %v", writeErr, found, readErr)
	}
}

func TestAnExpiredSessionCannotBeRefreshedByAnOverlappingWrite(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		writer := &afterSessionRead{Store: store.NewMemory()}
		ctx := inRequest(t, New("shop", WithSessionStore(writer), WithSessionTTL(time.Minute)), nil)
		id := must.Value(CreateSession(ctx))
		session := must.Value(GetSession(ctx, id))
		time.Sleep(40 * time.Second)
		must.OK(session.Set(ctx, "fact", "before"))
		time.Sleep(40 * time.Second)
		_ = must.Value(GetSession(ctx, id))
		writer.after = func() { time.Sleep(20 * time.Second) }

		writeErr := session.Set(ctx, "fact", "late")
		_, lookupErr := GetSession(ctx, id)

		if !errors.Is(writeErr, ErrInvalidSession) || !errors.Is(lookupErr, ErrInvalidSession) {
			t.Fatalf("change returned %v, lookup returned %v", writeErr, lookupErr)
		}
	})
}
