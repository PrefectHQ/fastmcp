package encrypted_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"github.com/prefectlabs/fastmcp-go/store"
	"github.com/prefectlabs/fastmcp-go/store/encrypted"
)

// This derives the storage key from an OAuth client secret the way Python
// FastMCP's OAuth proxy does, so the two read each other's encrypted
// values.
func ExampleStore() {
	signing, _ := encrypted.KeyFromSecret("upstream-client-secret", "fastmcp-jwt-signing-key")
	key, _ := encrypted.KeyFromSecret(signing, "fastmcp-storage-encryption-key")
	inner := store.NewMemory()
	s, err := encrypted.New(inner, key, encrypted.WithUnreadableAsMissing())
	if err != nil {
		log.Fatal(err)
	}

	ctx := context.Background()
	_ = s.Put(ctx, "mcp-upstream-tokens", "t1", json.RawMessage(`{"access_token": "secret"}`), store.NoExpiry)
	value, _, _ := s.Get(ctx, "mcp-upstream-tokens", "t1")
	raw, _, _ := inner.Get(ctx, "mcp-upstream-tokens", "t1")
	var envelope map[string]any
	_ = json.Unmarshal(raw, &envelope)
	fmt.Println(string(value), envelope["__encryption_version__"])
	// Output: {"access_token":"secret"} 1
}

// key is a Fernet key for the examples. Generate one with Python's
// Fernet.generate_key() or fernet-go's Key.Generate.
const key = "cw_0x689RpI-jtRR7oE8h_eQsKImvJapLeSbXpwF4e4="

func ExampleNew() {
	s, err := encrypted.New(store.NewMemory(), key)
	fmt.Println(s != nil, err)
	// Output: true <nil>
}

func ExampleOption() {
	opts := []encrypted.Option{encrypted.WithUnreadableAsMissing()}
	_, err := encrypted.New(store.NewMemory(), key, opts...)
	fmt.Println(err)
	// Output: <nil>
}

// After a key rotation, the new key encrypts and the old one still
// decrypts what it encrypted.
func ExampleWithPreviousKeys() {
	ctx := context.Background()
	inner := store.NewMemory()
	old, _ := encrypted.New(inner, key)
	_ = old.Put(ctx, "c", "k", json.RawMessage(`{"v": 1}`), store.NoExpiry)

	newKey, _ := encrypted.KeyFromSecret("a new secret", "fastmcp-jwt-signing-key")
	rotated, _ := encrypted.New(inner, newKey, encrypted.WithPreviousKeys(key))
	value, _, _ := rotated.Get(ctx, "c", "k")
	fmt.Println(string(value))
	// Output: {"v":1}
}

func ExampleWithUnreadableAsMissing() {
	ctx := context.Background()
	inner := store.NewMemory()
	old, _ := encrypted.New(inner, key)
	_ = old.Put(ctx, "c", "k", json.RawMessage(`{}`), store.NoExpiry)

	other, _ := encrypted.KeyFromSecret("another secret", "salt")
	s, _ := encrypted.New(inner, other, encrypted.WithUnreadableAsMissing())
	_, ok, err := s.Get(ctx, "c", "k")
	fmt.Println(ok, err)
	// Output: false <nil>
}

func ExampleErrDecrypt() {
	ctx := context.Background()
	inner := store.NewMemory()
	old, _ := encrypted.New(inner, key)
	_ = old.Put(ctx, "c", "k", json.RawMessage(`{}`), store.NoExpiry)

	other, _ := encrypted.KeyFromSecret("another secret", "salt")
	s, _ := encrypted.New(inner, other)
	_, _, err := s.Get(ctx, "c", "k")
	fmt.Println(errors.Is(err, encrypted.ErrDecrypt))
	// Output: true
}

func ExampleStore_Get() {
	ctx := context.Background()
	s, _ := encrypted.New(store.NewMemory(), key)
	_ = s.Put(ctx, "c", "k", json.RawMessage(`{"v": 1}`), store.NoExpiry)
	value, ok, err := s.Get(ctx, "c", "k")
	fmt.Println(string(value), ok, err)
	// Output: {"v":1} true <nil>
}

func ExampleStore_Put() {
	s, _ := encrypted.New(store.NewMemory(), key)
	err := s.Put(context.Background(), "c", "k", json.RawMessage(`{"v": 1}`), store.NoExpiry)
	fmt.Println(err)
	// Output: <nil>
}

func ExampleStore_Delete() {
	ctx := context.Background()
	s, _ := encrypted.New(store.NewMemory(), key)
	_ = s.Put(ctx, "c", "k", json.RawMessage(`{}`), store.NoExpiry)
	removed, _ := s.Delete(ctx, "c", "k")
	fmt.Println(removed)
	// Output: true
}

func ExampleStore_PutIfAbsent() {
	ctx := context.Background()
	s, _ := encrypted.New(store.NewMemory(), key)
	first, _ := s.PutIfAbsent(ctx, "jtis", "j1", json.RawMessage(`{}`), store.NoExpiry)
	second, _ := s.PutIfAbsent(ctx, "jtis", "j1", json.RawMessage(`{}`), store.NoExpiry)
	fmt.Println(first, second)
	// Output: true false
}

func ExampleStore_PutIfPresent() {
	ctx := context.Background()
	s, _ := encrypted.New(store.NewMemory(), key)
	_ = s.Put(ctx, "sessions", "a", json.RawMessage(`{}`), store.NoExpiry)
	replaced, _ := s.PutIfPresent(ctx, "sessions", "a", json.RawMessage(`{"count":1}`), store.NoExpiry)
	fmt.Println(replaced)
	// Output: true
}

func ExampleKeyFromSecret() {
	signing, _ := encrypted.KeyFromSecret("upstream-client-secret-value", "fastmcp-jwt-signing-key")
	fmt.Println(signing)
	// Output: zV4LCVWOhjosMbHA_rTBGDNG_J1TMKKYEpGBzt11oaI=
}

func ExampleKeyFromPassphrase() {
	signing, _ := encrypted.KeyFromPassphrase("my-signing-passphrase", "fastmcp-jwt-signing-key")
	fmt.Println(signing)
	// Output: kkvoLbVpse7WUa5Kmv-_wSFYIL1ECFsHcRnayab0zaM=
}
