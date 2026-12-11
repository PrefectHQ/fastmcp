package oauth_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/oauth"
)

// keyCase is one case of testdata/keys.json, which Python FastMCP's
// OAuthProxy key derivation produced.
type keyCase struct {
	UpstreamClientSecret *string `json:"upstream_client_secret"`
	JWTSigningKey        *string `json:"jwt_signing_key"`
	JWTSigningKeyBytes   *string `json:"jwt_signing_key_bytes"`
	SigningKey           string  `json:"signing_key"`
	StorageKey           string  `json:"storage_key"`
	StorageDir           string  `json:"storage_dir"`
}

func loadKeyCases(t *testing.T) []keyCase {
	t.Helper()
	var vectors struct{ Cases []keyCase }
	readVectors(t, "keys.json", &vectors)
	return vectors.Cases
}

// options builds the settings a case names. The bytes case holds the
// key's bytes as text, since the Python key is itself base64 text.
func (c keyCase) options() oauth.SigningKeyOptions {
	var opts oauth.SigningKeyOptions
	if c.UpstreamClientSecret != nil {
		opts.UpstreamClientSecret = *c.UpstreamClientSecret
	}
	if c.JWTSigningKey != nil {
		opts.JWTSigningKey = *c.JWTSigningKey
	}
	if c.JWTSigningKeyBytes != nil {
		opts.JWTSigningKeyBytes = []byte(*c.JWTSigningKeyBytes)
	}
	opts.Logger = slog.New(slog.DiscardHandler)
	return opts
}

func TestKeysMatchPythonVectors(t *testing.T) {
	t.Parallel()
	for _, c := range loadKeyCases(t) {
		t.Run(c.SigningKey, func(t *testing.T) {
			t.Parallel()
			signing, err := oauth.DeriveSigningKey(c.options())
			if err != nil {
				t.Fatal(err)
			}
			storage, err := oauth.DeriveStorageKey(signing)
			if err != nil {
				t.Fatal(err)
			}
			got := [3]string{string(signing), storage, oauth.StorageDirName(storage)}
			want := [3]string{c.SigningKey, c.StorageKey, c.StorageDir}
			if got != want {
				t.Errorf("keys = %q, want %q", got, want)
			}
		})
	}
}

func TestDeriveSigningKeyRefusesConflictingOrMissingMaterial(t *testing.T) {
	t.Parallel()
	cases := map[string]oauth.SigningKeyOptions{
		"nothing":          {},
		"empty strings":    {JWTSigningKey: "", UpstreamClientSecret: ""},
		"string and bytes": {JWTSigningKey: "a-long-passphrase", JWTSigningKeyBytes: []byte("key")},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if key, err := oauth.DeriveSigningKey(opts); err == nil {
				t.Errorf("DeriveSigningKey = %q, want an error", key)
			}
		})
	}
}

func TestDeriveSigningKeyPrefersTheConfiguredKeyOverTheSecret(t *testing.T) {
	t.Parallel()
	key, err := oauth.DeriveSigningKey(oauth.SigningKeyOptions{
		JWTSigningKeyBytes:   []byte("raw-key"),
		UpstreamClientSecret: "upstream-client-secret",
	})
	if err != nil || string(key) != "raw-key" {
		t.Errorf("DeriveSigningKey = %q, %v, want raw-key", key, err)
	}
}

func TestDeriveSigningKeyWarnsAboutAShortPassphrase(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{"short": true, "twelve-chars": false, "ünïcödé-ünï": true}
	for passphrase, warns := range cases {
		t.Run(passphrase, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			opts := oauth.SigningKeyOptions{JWTSigningKey: passphrase, Logger: slog.New(slog.NewTextHandler(&logs, nil))}
			if _, err := oauth.DeriveSigningKey(opts); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(logs.String(), "less than 12 characters"); got != warns {
				t.Errorf("warned = %v, want %v; logs: %s", got, warns, logs.String())
			}
		})
	}
}

func TestDeriveStorageKeyRefusesAKeyThatIsNotText(t *testing.T) {
	t.Parallel()
	for name, key := range map[string][]byte{"empty": nil, "binary": {0xff, 0xfe, 0x00}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, err := oauth.DeriveStorageKey(key); err == nil {
				t.Errorf("DeriveStorageKey = %q, want an error", got)
			}
		})
	}
}
