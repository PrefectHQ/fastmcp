// Package encrypted wraps a [store.Store] so that it encrypts each value
// with Fernet before it is stored, in the envelope Python FastMCP uses, so
// either can read values the other wrote.
//
// Python FastMCP's OAuth proxy wraps its store in py-key-value's
// FernetEncryptionWrapper, which stores each value as
//
//	{"__encrypted_data__": "<standard base64 of the Fernet token>",
//	 "__encryption_version__": 1}
//
// [Store] reads and writes that envelope. A stored value without
// "__encrypted_data__" was written without encryption, and Get returns it
// as it is, as Python does.
//
// [KeyFromSecret] and [KeyFromPassphrase] derive keys the way Python
// FastMCP derives its token signing key and its storage key.
package encrypted

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/fernet/fernet-go"

	"github.com/prefectlabs/fastmcp-go/store"
)

// ErrDecrypt is returned by Get for a value it cannot decrypt: one in a
// malformed envelope, encrypted with another key, or tampered with.
var ErrDecrypt = errors.New("store/encrypted: cannot decrypt the value")

const (
	dataField    = "__encrypted_data__"
	versionField = "__encryption_version__"
	// version is the envelope version py-key-value's Fernet wrapper
	// writes, and the newest it reads.
	version = 1
)

// Store encrypts each value with Fernet before it puts it in the store it
// wraps, and decrypts each value it gets.
type Store struct {
	inner      store.Store
	keys       []*fernet.Key
	unreadable bool
}

var _ store.Store = (*Store)(nil)

// An Option configures a [Store] in [New].
type Option func(*Store) error

// WithPreviousKeys adds keys that decrypt values but never encrypt them,
// so values written before a key rotation stay readable, as Python's
// MultiFernet does. Get tries the current key first, then these in order.
func WithPreviousKeys(keys ...string) Option {
	return func(s *Store) error {
		decoded, err := decodeKeys(keys)
		s.keys = append(s.keys, decoded...)
		return err
	}
}

// WithUnreadableAsMissing makes Get report a value it cannot decrypt as
// missing instead of returning [ErrDecrypt]. Python FastMCP's OAuth proxy
// configures its store this way, so after a key change its clients
// register again instead of failing.
func WithUnreadableAsMissing() Option {
	return func(s *Store) error {
		s.unreadable = true
		return nil
	}
}

// New returns a store that encrypts the values it puts in inner with key,
// a Fernet key: 32 bytes in URL-safe base64, as Python's
// Fernet.generate_key returns and [KeyFromSecret] derives.
func New(inner store.Store, key string, opts ...Option) (*Store, error) {
	keys, err := decodeKeys([]string{key})
	s := &Store{inner: inner, keys: keys}
	for _, opt := range opts {
		err = errors.Join(err, opt(s))
	}
	if err != nil {
		return nil, err
	}
	return s, nil
}

func decodeKeys(keys []string) ([]*fernet.Key, error) {
	decoded := make([]*fernet.Key, 0, len(keys))
	for _, k := range keys {
		d, err := fernet.DecodeKey(k)
		if err != nil {
			return nil, fmt.Errorf("store/encrypted: a key is not a Fernet key: %w", err)
		}
		decoded = append(decoded, d)
	}
	return decoded, nil
}

// Get returns the decrypted value under collection and key.
func (s *Store) Get(ctx context.Context, collection, key string) (json.RawMessage, bool, error) {
	value, ok, err := s.inner.Get(ctx, collection, key)
	if !ok || err != nil {
		return nil, false, err
	}
	var envelope map[string]json.RawMessage
	_ = json.Unmarshal(value, &envelope) // A store returns only JSON objects.
	if _, encrypted := envelope[dataField]; !encrypted {
		return value, true, nil
	}
	plain, err := s.decrypt(envelope)
	if err != nil && s.unreadable {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return plain, true, nil
}

// decrypt opens an envelope the way py-key-value's BaseEncryptionWrapper
// does: the version must be an integer no newer than this package writes,
// and the data a string of standard base64 holding a Fernet token.
func (s *Store) decrypt(envelope map[string]json.RawMessage) (json.RawMessage, error) {
	var v int
	var data string
	if json.Unmarshal(envelope[versionField], &v) != nil || json.Unmarshal(envelope[dataField], &data) != nil {
		return nil, fmt.Errorf("%w: the envelope is malformed", ErrDecrypt)
	}
	if v > version {
		return nil, fmt.Errorf("%w: envelope version %d is newer than %d", ErrDecrypt, v, version)
	}
	token, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDecrypt, err)
	}
	// A ttl of zero skips the token's age check, as Python's decrypt does
	// without a ttl; the store's own expiry applies instead.
	plain := fernet.VerifyAndDecrypt(token, 0, s.keys)
	if plain == nil {
		return nil, fmt.Errorf("%w: no key verifies the token", ErrDecrypt)
	}
	if !isObject(plain) {
		return nil, fmt.Errorf("%w: the decrypted value is not a JSON object", ErrDecrypt)
	}
	return plain, nil
}

func isObject(data []byte) bool {
	var v map[string]json.RawMessage
	return json.Unmarshal(data, &v) == nil && v != nil
}

// Put encrypts value with the store's key and puts the envelope in the
// inner store.
func (s *Store) Put(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) error {
	envelope, err := s.seal(value)
	if err != nil {
		return err
	}
	return s.inner.Put(ctx, collection, key, envelope, ttl)
}

// PutIfAbsent encrypts value with the store's key and puts the envelope
// in the inner store unless a value that has not expired is there.
func (s *Store) PutIfAbsent(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) (bool, error) {
	envelope, err := s.seal(value)
	if err != nil {
		return false, err
	}
	return s.inner.PutIfAbsent(ctx, collection, key, envelope, ttl)
}

// PutIfPresent encrypts value and replaces the envelope only while it is live.
func (s *Store) PutIfPresent(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) (bool, error) {
	envelope, err := s.seal(value)
	if err != nil {
		return false, err
	}
	return s.inner.PutIfPresent(ctx, collection, key, envelope, ttl)
}

// seal returns the envelope that holds value encrypted with the store's
// key.
func (s *Store) seal(value json.RawMessage) (json.RawMessage, error) {
	if !isObject(value) {
		return nil, store.ErrInvalidValue
	}
	var compact bytes.Buffer
	_ = json.Compact(&compact, value) // isObject has already parsed value.
	// EncryptAndSign fails only when crypto/rand does, and since Go 1.24
	// crypto/rand crashes the program instead of returning an error.
	token, _ := fernet.EncryptAndSign(compact.Bytes(), s.keys[0])
	envelope, _ := json.Marshal(map[string]any{
		dataField:    base64.StdEncoding.EncodeToString(token),
		versionField: version,
	})
	return envelope, nil
}

// Delete removes the value under collection and key from the inner store,
// and reports whether this call removed a value that had not expired.
func (s *Store) Delete(ctx context.Context, collection, key string) (bool, error) {
	return s.inner.Delete(ctx, collection, key)
}

// KeyFromSecret derives a Fernet key from high-entropy material, such as an
// OAuth client secret, with HKDF-SHA256, the salt, and the info "Fernet".
// It is Python FastMCP's derive_jwt_key with high_entropy_material. Python
// FastMCP's OAuth proxy derives its token signing key from the upstream
// client secret with the salt "fastmcp-jwt-signing-key", and its storage
// key from the signing key with the salt "fastmcp-storage-encryption-key".
// The key it returns is URL-safe base64 text, and that text, not the bytes
// it encodes, is the input for the next derivation and the HS256 key for
// the tokens the proxy issues.
func KeyFromSecret(secret, salt string) (string, error) {
	k, err := hkdf.Key(sha256.New, []byte(secret), []byte(salt), "Fernet", 32)
	return base64.URLEncoding.EncodeToString(k), err
}

// KeyFromPassphrase derives a Fernet key from low-entropy material, such as
// a passphrase a person chose, with PBKDF2-HMAC-SHA256 at 1,000,000
// iterations and the salt. It is Python FastMCP's derive_jwt_key with
// low_entropy_material, which its OAuth proxy runs on a jwt_signing_key
// given as a string, with the salt "fastmcp-jwt-signing-key".
func KeyFromPassphrase(passphrase, salt string) (string, error) {
	k, err := pbkdf2.Key(sha256.New, passphrase, []byte(salt), 1_000_000, 32)
	return base64.URLEncoding.EncodeToString(k), err
}
