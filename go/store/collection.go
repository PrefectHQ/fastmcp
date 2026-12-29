package store

import (
	"context"
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"time"
)

// Collection reads and writes values of type T, as JSON, in one collection
// of a [Store], in the layout Python FastMCP's PydanticAdapter uses. A
// struct or a map, or a pointer to one, is stored as the JSON object it
// encodes to. Any other T, such as a slice, a string, or a [time.Time], is
// stored wrapped in an object as {"items": value}, as PydanticAdapter
// stores a type whose JSON schema is not an object.
type Collection[T any] struct {
	store Store
	name  string
	// wrap is whether values are stored as {"items": value}.
	wrap bool
}

// NewCollection returns the collection called name in s.
func NewCollection[T any](s Store, name string) Collection[T] {
	return Collection[T]{store: s, name: name, wrap: !encodesToObject(reflect.TypeFor[T]())}
}

var (
	jsonMarshaler = reflect.TypeFor[json.Marshaler]()
	textMarshaler = reflect.TypeFor[encoding.TextMarshaler]()
)

// encodesToObject reports whether encoding/json encodes every value of t
// as a JSON object. A type with its own marshaling method counts as not
// encoding to one, since the method can write anything: time.Time is a
// struct that encodes to a string.
func encodesToObject(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	for _, m := range []reflect.Type{jsonMarshaler, textMarshaler} {
		if t.Implements(m) || reflect.PointerTo(t).Implements(m) {
			return false
		}
	}
	return t.Kind() == reflect.Struct || t.Kind() == reflect.Map
}

// wrapped is the object a value that is not an object is stored in.
type wrapped[T any] struct {
	Items T `json:"items"`
}

// Get returns the value under key, and false when there is none. It
// returns an error when the stored JSON does not decode into T, or, for a
// T that is stored wrapped, has no "items" member.
func (c Collection[T]) Get(ctx context.Context, key string) (T, bool, error) {
	var v T
	data, ok, err := c.store.Get(ctx, c.name, key)
	if !ok || err != nil {
		return v, false, err
	}
	if c.wrap {
		var w struct {
			Items *json.RawMessage `json:"items"`
		}
		err = json.Unmarshal(data, &w)
		switch {
		case err == nil && w.Items == nil:
			err = fmt.Errorf("no %q member", "items")
		case err == nil:
			data = *w.Items
		}
	}
	if err == nil {
		err = json.Unmarshal(data, &v)
	}
	if err != nil {
		return v, false, fmt.Errorf("store: decoding %q in collection %q: %w", key, c.name, err)
	}
	return v, true, nil
}

// Put stores value under key. It expires after ttl, which must be
// positive, or never when ttl is [NoExpiry].
func (c Collection[T]) Put(ctx context.Context, key string, value T, ttl time.Duration) error {
	data, err := c.encode(key, value)
	if err != nil {
		return err
	}
	return c.store.Put(ctx, c.name, key, data, ttl)
}

// PutIfAbsent stores value under key unless a value that has not expired
// is there, and reports whether it stored it. Of several callers at once,
// at most one sees true.
func (c Collection[T]) PutIfAbsent(ctx context.Context, key string, value T, ttl time.Duration) (bool, error) {
	data, err := c.encode(key, value)
	if err != nil {
		return false, err
	}
	return c.store.PutIfAbsent(ctx, c.name, key, data, ttl)
}

// PutIfPresent replaces the value under key only while it is live.
func (c Collection[T]) PutIfPresent(ctx context.Context, key string, value T, ttl time.Duration) (bool, error) {
	data, err := c.encode(key, value)
	if err != nil {
		return false, err
	}
	return c.store.PutIfPresent(ctx, c.name, key, data, ttl)
}

// encode returns value's JSON as the collection stores it.
func (c Collection[T]) encode(key string, value T) ([]byte, error) {
	var data []byte
	var err error
	if c.wrap {
		data, err = json.Marshal(wrapped[T]{value})
	} else {
		data, err = json.Marshal(value)
	}
	if err != nil {
		return nil, fmt.Errorf("store: encoding %q in collection %q: %w", key, c.name, err)
	}
	return data, nil
}

// Delete removes the value under key, and reports whether this call
// removed a value that had not expired.
func (c Collection[T]) Delete(ctx context.Context, key string) (bool, error) {
	return c.store.Delete(ctx, c.name, key)
}
