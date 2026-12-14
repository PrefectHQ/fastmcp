package store_test

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/store"
)

type client struct {
	ID           string   `json:"client_id"`
	RedirectURIs []string `json:"redirect_uris"`
}

func TestCollectionRoundTripsAValue(t *testing.T) {
	t.Parallel()
	clients := store.NewCollection[client](store.NewMemory(), "clients")
	want := client{ID: "abc", RedirectURIs: []string{"http://127.0.0.1/cb"}}
	if err := clients.Put(t.Context(), "abc", want, time.Hour); err != nil {
		t.Fatal(err)
	}

	got, ok, err := clients.Get(t.Context(), "abc")

	if err != nil || !ok || got.ID != want.ID || len(got.RedirectURIs) != 1 {
		t.Errorf("got %+v, %v, %v", got, ok, err)
	}
}

func TestCollectionReportsAMissingKey(t *testing.T) {
	t.Parallel()
	clients := store.NewCollection[client](store.NewMemory(), "clients")

	_, ok, err := clients.Get(t.Context(), "abc")

	if ok || err != nil {
		t.Errorf("got %v, %v", ok, err)
	}
}

func TestCollectionDeleteReportsWhetherItRemovedTheKey(t *testing.T) {
	t.Parallel()
	clients := store.NewCollection[client](store.NewMemory(), "clients")
	if err := clients.Put(t.Context(), "abc", client{}, store.NoExpiry); err != nil {
		t.Fatal(err)
	}

	first, err1 := clients.Delete(t.Context(), "abc")
	second, err2 := clients.Delete(t.Context(), "abc")

	if !first || second || err1 != nil || err2 != nil {
		t.Errorf("got %v, %v then %v, %v", first, err1, second, err2)
	}
}

func TestCollectionGetFailsOnAValueThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	s := store.NewMemory()
	if err := s.Put(t.Context(), "clients", "abc", json.RawMessage(`{"client_id": 7}`), store.NoExpiry); err != nil {
		t.Fatal(err)
	}

	_, ok, err := store.NewCollection[client](s, "clients").Get(t.Context(), "abc")

	if ok || err == nil {
		t.Errorf("got %v, %v", ok, err)
	}
}

func TestCollectionPutFailsOnAValueThatDoesNotEncode(t *testing.T) {
	t.Parallel()
	funcs := store.NewCollection[func()](store.NewMemory(), "funcs")

	if err := funcs.Put(t.Context(), "f", func() {}, store.NoExpiry); err == nil {
		t.Error("Put stored a func")
	}
	if stored, err := funcs.PutIfAbsent(t.Context(), "f", func() {}, store.NoExpiry); stored || err == nil {
		t.Errorf("PutIfAbsent = %v, %v for a func", stored, err)
	}
	if stored, err := funcs.PutIfPresent(t.Context(), "f", func() {}, store.NoExpiry); stored || err == nil {
		t.Errorf("PutIfPresent = %v, %v for a func", stored, err)
	}
}

// pythonCollection is testdata/python-collection.json: the JSON object
// Python's PydanticAdapter stores for each value of
// interop/testdata/store_python.py's ADAPTED, by name.
func pythonCollection(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile("testdata/python-collection.json")
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// sharesPythonsLayout checks that a Collection[T] stores value as Python
// stored the value it called name, and reads Python's object back as
// value.
func sharesPythonsLayout[T any](name string, value T) func(t *testing.T, python map[string]json.RawMessage) {
	return func(t *testing.T, python map[string]json.RawMessage) {
		t.Helper()
		s := store.NewMemory()
		c := store.NewCollection[T](s, "c")
		if err := c.Put(t.Context(), "go", value, store.NoExpiry); err != nil {
			t.Fatal(err)
		}
		if err := s.Put(t.Context(), "c", "python", python[name], store.NoExpiry); err != nil {
			t.Fatal(err)
		}

		goStored, _, err := s.Get(t.Context(), "c", "go")
		got, ok, getErr := c.Get(t.Context(), "python")

		if err != nil || !sameJSON(goStored, python[name]) {
			t.Errorf("Go stored %s, %v; Python stored %s", goStored, err, python[name])
		}
		if getErr != nil || !ok || !reflect.DeepEqual(got, value) {
			t.Errorf("Go read Python's %s as %#v, %v, %v; want %#v", name, got, ok, getErr, value)
		}
	}
}

func TestCollectionSharesPydanticAdaptersLayout(t *testing.T) {
	t.Parallel()
	python := pythonCollection(t)
	pythonClient := client{ID: "app", RedirectURIs: []string{"http://127.0.0.1:8080/callback"}}
	cases := []struct {
		name  string
		check func(t *testing.T, python map[string]json.RawMessage)
	}{
		{"a slice of maps", sharesPythonsLayout("tools", []map[string]any{{"name": "add", "description": "Adds."}, {"name": "sub"}})},
		{"a slice of strings", sharesPythonsLayout("names", []string{"a", "b"})},
		{"a string", sharesPythonsLayout("text", "hello")},
		{"an int", sharesPythonsLayout("count", 3)},
		{"a time", sharesPythonsLayout("when", time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))},
		{"a map", sharesPythonsLayout("scores", map[string]int{"a": 1})},
		{"a struct", sharesPythonsLayout("client", pythonClient)},
		{"a pointer to a struct", sharesPythonsLayout("client", &pythonClient)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.check(t, python)
		})
	}
}

func TestCollectionGetFailsOnAValueWithoutItsItems(t *testing.T) {
	t.Parallel()
	s := store.NewMemory()
	if err := s.Put(t.Context(), "names", "k", json.RawMessage(`{"a": 1}`), store.NoExpiry); err != nil {
		t.Fatal(err)
	}

	_, ok, err := store.NewCollection[[]string](s, "names").Get(t.Context(), "k")

	if ok || err == nil {
		t.Errorf("got %v, %v", ok, err)
	}
}
