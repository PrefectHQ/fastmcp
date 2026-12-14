package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/prefectlabs/fastmcp-go/store"
)

// A Store holds JSON objects by collection and key. Every implementation
// behaves the same way, so code written against the interface runs on
// memory in tests and on Redis in production.
func ExampleStore() {
	ctx := context.Background()
	var s store.Store = store.NewMemory()

	_ = s.Put(ctx, "codes", "abc", json.RawMessage(`{"client_id": "app"}`), 5*time.Minute)
	value, ok, _ := s.Get(ctx, "codes", "abc")
	fmt.Println(string(value), ok)
	// Output: {"client_id":"app"} true
}

// Delete reports whether this call removed a value that had not expired,
// so of two requests that redeem the same single-use code, only one
// succeeds, and neither succeeds once the code has expired.
func ExampleStore_singleUse() {
	ctx := context.Background()
	s := store.NewMemory()
	_ = s.Put(ctx, "codes", "abc", json.RawMessage(`{}`), time.Minute)

	first, _ := s.Delete(ctx, "codes", "abc")
	second, _ := s.Delete(ctx, "codes", "abc")
	fmt.Println(first, second)
	// Output: true false
}

func ExampleErrInvalidValue() {
	err := store.NewMemory().Put(context.Background(), "c", "k", json.RawMessage(`[1, 2]`), store.NoExpiry)
	fmt.Println(errors.Is(err, store.ErrInvalidValue))
	// Output: true
}

// A TTL computed from a deadline that has passed is zero or negative, and
// Put rejects it rather than keeping the value forever.
func ExampleErrInvalidTTL() {
	deadline := time.Now().Add(-time.Second)
	err := store.NewMemory().Put(context.Background(), "c", "k", json.RawMessage(`{}`), time.Until(deadline))
	fmt.Println(errors.Is(err, store.ErrInvalidTTL))
	// Output: true
}

// A value stored with NoExpiry stays until it is deleted.
func ExampleNoExpiry() {
	ctx := context.Background()
	s := store.NewMemory()
	_ = s.Put(ctx, "mcp-oauth-proxy-clients", "app", json.RawMessage(`{"client_id": "app"}`), store.NoExpiry)

	_, ok, _ := s.Get(ctx, "mcp-oauth-proxy-clients", "app")
	fmt.Println(ok)
	// Output: true
}

func ExampleEntry() {
	e := store.Entry{
		Collection: "clients",
		Key:        "app",
		Value:      json.RawMessage(`{"name":"App"}`),
		CreatedAt:  time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
	}
	doc, _ := json.Marshal(e)
	fmt.Println(string(doc))
	// Output: {"collection":"clients","created_at":"2026-12-10T12:00:00.000000+00:00","key":"app","value":{"name":"App"},"version":1}
}

func ExampleNewEntry() {
	e, _ := store.NewEntry(json.RawMessage(`{"a": 1}`), time.Hour)
	fmt.Println(string(e.Value), e.ExpiresAt.Sub(e.CreatedAt))
	// Output: {"a":1} 1h0m0s
}

func ExampleEntry_Expired() {
	e := store.Entry{ExpiresAt: time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC)}
	fmt.Println(e.Expired(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)))
	fmt.Println(e.Expired(time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC)))
	// Output:
	// false
	// true
}

func ExampleEntry_MarshalJSON() {
	e := store.Entry{Value: json.RawMessage(`{}`), CreatedAt: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	doc, _ := e.MarshalJSON()
	fmt.Println(string(doc))
	// Output: {"created_at":"2026-12-10T12:00:00.000000+00:00","value":{},"version":1}
}

// UnmarshalJSON reads the documents Python's py-key-value writes.
func ExampleEntry_UnmarshalJSON() {
	var e store.Entry
	_ = e.UnmarshalJSON([]byte(`{"created_at": "2026-12-10T12:00:00+00:00", "expires_at": "2026-12-10T13:00:00+00:00", "value": {"a": 1}, "version": 1}`))
	fmt.Println(string(e.Value), e.ExpiresAt.Sub(e.CreatedAt))
	// Output: {"a": 1} 1h0m0s
}

func ExampleMemory() {
	m := store.NewMemory()
	_, ok, _ := m.Get(context.Background(), "c", "k")
	fmt.Println(ok)
	// Output: false
}

func ExampleNewMemory() {
	m := store.NewMemory()
	_ = m.Put(context.Background(), "c", "k", json.RawMessage(`{"v": 1}`), store.NoExpiry)
	value, _, _ := m.Get(context.Background(), "c", "k")
	fmt.Println(string(value))
	// Output: {"v":1}
}

func ExampleMemory_Get() {
	m := store.NewMemory()
	_ = m.Put(context.Background(), "c", "k", json.RawMessage(`{"v": 1}`), store.NoExpiry)
	value, ok, err := m.Get(context.Background(), "c", "k")
	fmt.Println(string(value), ok, err)
	// Output: {"v":1} true <nil>
}

func ExampleMemory_Put() {
	m := store.NewMemory()
	err := m.Put(context.Background(), "sessions", "s1", json.RawMessage(`{"user": "ada"}`), 30*time.Minute)
	fmt.Println(err)
	// Output: <nil>
}

func ExampleMemory_Delete() {
	m := store.NewMemory()
	_ = m.Put(context.Background(), "c", "k", json.RawMessage(`{}`), store.NoExpiry)
	removed, _ := m.Delete(context.Background(), "c", "k")
	fmt.Println(removed)
	// Output: true
}

// Of several requests that present the same assertion ID, one records it.
func ExampleMemory_PutIfAbsent() {
	m := store.NewMemory()
	first, _ := m.PutIfAbsent(context.Background(), "jtis", "j1", json.RawMessage(`{}`), time.Minute)
	second, _ := m.PutIfAbsent(context.Background(), "jtis", "j1", json.RawMessage(`{}`), time.Minute)
	fmt.Println(first, second)
	// Output: true false
}

func ExampleMemory_PutIfPresent() {
	ctx := context.Background()
	m := store.NewMemory()
	_ = m.Put(ctx, "sessions", "a", json.RawMessage(`{}`), time.Hour)
	replaced, _ := m.PutIfPresent(ctx, "sessions", "a", json.RawMessage(`{"count":1}`), time.Hour)
	fmt.Println(replaced)
	// Output: true
}

// Client is a record that a Collection stores as JSON.
type Client struct {
	ID           string   `json:"client_id"`
	RedirectURIs []string `json:"redirect_uris"`
}

func ExampleCollection() {
	ctx := context.Background()
	clients := store.NewCollection[Client](store.NewMemory(), "mcp-oauth-proxy-clients")

	_ = clients.Put(ctx, "app", Client{ID: "app", RedirectURIs: []string{"http://127.0.0.1:8080/callback"}}, store.NoExpiry)
	c, ok, _ := clients.Get(ctx, "app")
	fmt.Println(c.RedirectURIs[0], ok)
	// Output: http://127.0.0.1:8080/callback true
}

// A value that does not encode to a JSON object, such as a slice, is
// stored as {"items": value}, as Python's PydanticAdapter stores a list.
func ExampleCollection_slice() {
	ctx := context.Background()
	s := store.NewMemory()
	tools := store.NewCollection[[]string](s, "tools")

	_ = tools.Put(ctx, "names", []string{"add", "subtract"}, time.Hour)
	raw, _, _ := s.Get(ctx, "tools", "names")
	fmt.Println(string(raw))
	// Output: {"items":["add","subtract"]}
}

func ExampleNewCollection() {
	clients := store.NewCollection[Client](store.NewMemory(), "clients")
	_, ok, _ := clients.Get(context.Background(), "app")
	fmt.Println(ok)
	// Output: false
}

func ExampleCollection_Get() {
	ctx := context.Background()
	clients := store.NewCollection[Client](store.NewMemory(), "clients")
	_ = clients.Put(ctx, "app", Client{ID: "app"}, store.NoExpiry)
	c, ok, err := clients.Get(ctx, "app")
	fmt.Println(c.ID, ok, err)
	// Output: app true <nil>
}

func ExampleCollection_Put() {
	clients := store.NewCollection[Client](store.NewMemory(), "clients")
	err := clients.Put(context.Background(), "app", Client{ID: "app"}, time.Hour)
	fmt.Println(err)
	// Output: <nil>
}

func ExampleCollection_Delete() {
	ctx := context.Background()
	clients := store.NewCollection[Client](store.NewMemory(), "clients")
	_ = clients.Put(ctx, "app", Client{ID: "app"}, store.NoExpiry)
	first, _ := clients.Delete(ctx, "app")
	second, _ := clients.Delete(ctx, "app")
	fmt.Println(first, second)
	// Output: true false
}

func ExampleCollection_PutIfAbsent() {
	ctx := context.Background()
	clients := store.NewCollection[Client](store.NewMemory(), "clients")
	first, _ := clients.PutIfAbsent(ctx, "app", Client{ID: "app"}, store.NoExpiry)
	second, _ := clients.PutIfAbsent(ctx, "app", Client{ID: "other"}, store.NoExpiry)
	fmt.Println(first, second)
	// Output: true false
}

func ExampleCollection_PutIfPresent() {
	ctx := context.Background()
	clients := store.NewCollection[Client](store.NewMemory(), "clients")
	_ = clients.Put(ctx, "app", Client{ID: "app"}, time.Minute)
	replaced, _ := clients.PutIfPresent(ctx, "app", Client{ID: "app"}, time.Hour)
	fmt.Println(replaced)
	// Output: true
}
