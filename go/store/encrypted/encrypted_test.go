package encrypted_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/fernet/fernet-go"

	"github.com/PrefectHQ/fastmcp/go/store"
	"github.com/PrefectHQ/fastmcp/go/store/encrypted"
	"github.com/PrefectHQ/fastmcp/go/store/file"
	"github.com/PrefectHQ/fastmcp/go/store/storetest"
)

// The inputs interop/testdata/store_python.py derives its keys from.
const (
	pythonClientSecret = "upstream-client-secret-value"
	pythonPassphrase   = "my-signing-passphrase"
)

// pythonKeys is testdata/python-keys.json, which
// interop/testdata/store_python.py writes with Python FastMCP's own key
// derivation and token issuer.
type pythonKeys struct {
	SigningKeyFromSecret     string `json:"signing_key_from_secret"`
	SigningKeyFromPassphrase string `json:"signing_key_from_passphrase"`
	StorageKey               string `json:"storage_key"`
	StorageDirectory         string `json:"storage_directory"`
	OldKey                   string `json:"old_key"`
	HS256Token               string `json:"hs256_token"`
}

func readPythonKeys(t *testing.T) pythonKeys {
	t.Helper()
	data, err := os.ReadFile("testdata/python-keys.json")
	if err != nil {
		t.Fatal(err)
	}
	var keys pythonKeys
	if err := json.Unmarshal(data, &keys); err != nil {
		t.Fatal(err)
	}
	return keys
}

// newKey returns a random Fernet key.
func newKey(t *testing.T) string {
	t.Helper()
	var k fernet.Key
	if err := k.Generate(); err != nil {
		t.Fatal(err)
	}
	return k.Encode()
}

func wrap(t *testing.T, inner store.Store, key string, opts ...encrypted.Option) *encrypted.Store {
	t.Helper()
	s, err := encrypted.New(inner, key, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestStore(t *testing.T) {
	t.Parallel()
	storetest.Run(t, func(t *testing.T) store.Store {
		t.Helper()
		return wrap(t, store.NewMemory(), newKey(t))
	})
}

func TestKeysMatchPython(t *testing.T) {
	t.Parallel()
	py := readPythonKeys(t)

	signing, err1 := encrypted.KeyFromSecret(pythonClientSecret, "fastmcp-jwt-signing-key")
	fromPassphrase, err2 := encrypted.KeyFromPassphrase(pythonPassphrase, "fastmcp-jwt-signing-key")
	storage, err3 := encrypted.KeyFromSecret(signing, "fastmcp-storage-encryption-key")
	sum := sha256.Sum256([]byte(storage))

	if err := errors.Join(err1, err2, err3); err != nil {
		t.Fatal(err)
	}
	got := []string{signing, fromPassphrase, storage, hex.EncodeToString(sum[:])[:12]}
	want := []string{py.SigningKeyFromSecret, py.SigningKeyFromPassphrase, py.StorageKey, py.StorageDirectory}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

// TestTheSigningKeyTextSignsPythonsTokens checks the sixth part of the
// shared-store contract: FastMCP signs its HS256 tokens with the base64url
// text of the derived key, not the 32 bytes it encodes.
func TestTheSigningKeyTextSignsPythonsTokens(t *testing.T) {
	t.Parallel()
	py := readPythonKeys(t)
	dot := strings.LastIndexByte(py.HS256Token, '.')
	mac := hmac.New(sha256.New, []byte(py.SigningKeyFromSecret))
	mac.Write([]byte(py.HS256Token[:dot]))

	if got := base64.RawURLEncoding.EncodeToString(mac.Sum(nil)); got != py.HS256Token[dot+1:] {
		t.Errorf("signature %s, Python's is %s", got, py.HS256Token[dot+1:])
	}
}

// pythonTree opens a copy of testdata/python-tree, which Python FastMCP's
// FernetEncryptionWrapper wrote over a file store.
func pythonTree(t *testing.T) *file.Store {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/python-tree")); err != nil {
		t.Fatal(err)
	}
	s, err := file.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestStoreReadsValuesPythonEncrypted(t *testing.T) {
	t.Parallel()
	py := readPythonKeys(t)
	s := wrap(t, pythonTree(t), py.StorageKey)
	cases := []struct{ collection, key, want string }{
		{
			"mcp-oauth-proxy-clients", "https://claude.ai/oauth/claude-code-client-metadata",
			`{"client_id": "https://claude.ai/oauth/claude-code-client-metadata", "redirect_uris": ["http://127.0.0.1:33418/callback"], "scope": "read write"}`,
		},
		{"mcp-upstream-tokens", "a1b2c3", `{"access_token": "at-ключ", "expires_in": 3600, "nested": {"list": [1, 2.5, null, true]}}`},
		{"plain_collection", "plain_key", `{"n": 1}`},
		{"mcp-upstream-tokens", "unencrypted", `{"plain": true}`},
	}
	for _, c := range cases {
		got, ok, err := s.Get(t.Context(), c.collection, c.key)
		if err != nil || !ok || !sameJSON(got, c.want) {
			t.Errorf("%s/%s: got %s, %v, %v; want %s", c.collection, c.key, got, ok, err, c.want)
		}
	}
}

func TestStoreReportsAnExpiredValueAsMissing(t *testing.T) {
	t.Parallel()
	s := wrap(t, pythonTree(t), readPythonKeys(t).StorageKey)

	_, ok, err := s.Get(t.Context(), "mcp-oauth-proxy-clients", "expired")

	if ok || err != nil {
		t.Errorf("got %v, %v", ok, err)
	}
}

func TestAValueUnderAnOldKey(t *testing.T) {
	t.Parallel()
	py := readPythonKeys(t)
	cases := []struct {
		name    string
		opts    []encrypted.Option
		wantOK  bool
		wantErr error
	}{
		{"fails to decrypt", nil, false, encrypted.ErrDecrypt},
		{"reads as missing when unreadable values do", []encrypted.Option{encrypted.WithUnreadableAsMissing()}, false, nil},
		{"decrypts with the old key as a previous key", []encrypted.Option{encrypted.WithPreviousKeys(newKey(t), py.OldKey)}, true, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := wrap(t, pythonTree(t), py.StorageKey, c.opts...)

			got, ok, err := s.Get(t.Context(), "mcp-upstream-tokens", "old-key")

			if ok != c.wantOK || !errors.Is(err, c.wantErr) || ok && !sameJSON(got, `{"rotated": true}`) {
				t.Errorf("got %s, %v, %v", got, ok, err)
			}
		})
	}
}

func TestPutWritesPythonsEnvelope(t *testing.T) {
	t.Parallel()
	inner := store.NewMemory()
	key := newKey(t)
	if err := wrap(t, inner, key).Put(t.Context(), "c", "k", json.RawMessage(`{"a": [1, 2]}`), store.NoExpiry); err != nil {
		t.Fatal(err)
	}

	raw, _, err := inner.Get(t.Context(), "c", "k")
	var envelope struct {
		Data    string `json:"__encrypted_data__"`
		Version int    `json:"__encryption_version__"`
	}
	decodeErr := json.Unmarshal(raw, &envelope)
	token, base64Err := base64.StdEncoding.DecodeString(envelope.Data)
	plain := fernet.VerifyAndDecrypt(token, 0, fernet.MustDecodeKeys(key))

	if joined := errors.Join(err, decodeErr, base64Err); joined != nil || envelope.Version != 1 || string(plain) != `{"a":[1,2]}` {
		t.Errorf("stored %s: version %d, plaintext %q, %v", raw, envelope.Version, plain, joined)
	}
}

func TestGetRejectsAMalformedEnvelope(t *testing.T) {
	t.Parallel()
	key := newKey(t)
	token := func(plain string) string {
		tok, err := fernet.EncryptAndSign([]byte(plain), fernet.MustDecodeKeys(key)[0])
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(tok)
	}
	cases := map[string]string{
		"no version":              `{"__encrypted_data__": "` + token(`{}`) + `"}`,
		"a string version":        `{"__encrypted_data__": "` + token(`{}`) + `", "__encryption_version__": "1"}`,
		"a fractional version":    `{"__encrypted_data__": "` + token(`{}`) + `", "__encryption_version__": 1.5}`,
		"a newer version":         `{"__encrypted_data__": "` + token(`{}`) + `", "__encryption_version__": 2}`,
		"data that is a number":   `{"__encrypted_data__": 7, "__encryption_version__": 1}`,
		"data that is not base64": `{"__encrypted_data__": "*", "__encryption_version__": 1}`,
		"another key's token":     `{"__encrypted_data__": "` + base64.StdEncoding.EncodeToString([]byte("gAAAAA")) + `", "__encryption_version__": 1}`,
		"a value not an object":   `{"__encrypted_data__": "` + token(`[1]`) + `", "__encryption_version__": 1}`,
	}
	for name, envelope := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inner := store.NewMemory()
			if err := inner.Put(t.Context(), "c", "k", json.RawMessage(envelope), store.NoExpiry); err != nil {
				t.Fatal(err)
			}

			_, ok, err := wrap(t, inner, key).Get(t.Context(), "c", "k")

			if ok || !errors.Is(err, encrypted.ErrDecrypt) {
				t.Errorf("got %v, %v", ok, err)
			}
		})
	}
}

func TestNewRejectsAKeyThatIsNotAFernetKey(t *testing.T) {
	t.Parallel()
	valid := newKey(t)
	cases := []struct {
		name string
		key  string
		opts []encrypted.Option
	}{
		{"the key", "short", nil},
		{"a previous key", valid, []encrypted.Option{encrypted.WithPreviousKeys("short")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := encrypted.New(store.NewMemory(), c.key, c.opts...); err == nil {
				t.Error("New accepted the key")
			}
		})
	}
}

func TestGetReturnsTheInnerStoresError(t *testing.T) {
	t.Parallel()
	inner, err := file.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inner.Close() })

	_, _, err = wrap(t, inner, newKey(t)).Get(t.Context(), "S_reserved", "k")

	if err == nil {
		t.Error("Get hid the inner store's error")
	}
}

func sameJSON(got json.RawMessage, want string) bool {
	var g, w any
	return json.Unmarshal(got, &g) == nil && json.Unmarshal([]byte(want), &w) == nil && reflect.DeepEqual(g, w)
}
