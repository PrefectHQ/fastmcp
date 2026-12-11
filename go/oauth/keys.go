package oauth

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"unicode/utf8"

	"github.com/prefectlabs/fastmcp-go/store/encrypted"
)

// The salts Python FastMCP's OAuth proxy derives its keys with. They are
// part of the keys' identity: a different salt gives a different key, and
// tokens and stored values from a Python server would no longer read.
const (
	signingKeySalt = "fastmcp-jwt-signing-key"
	storageKeySalt = "fastmcp-storage-encryption-key"
)

// minPassphraseLength is the passphrase length below which Python FastMCP
// warns that a JWT signing key passphrase is short.
const minPassphraseLength = 12

// SigningKeyOptions name the material an OAuth proxy derives its token
// signing key from: the jwt_signing_key and upstream_client_secret
// arguments of Python FastMCP's OAuthProxy. Set at most one of
// JWTSigningKey and JWTSigningKeyBytes; with neither, the key comes from
// UpstreamClientSecret. An empty string or slice counts as not set.
type SigningKeyOptions struct {
	// JWTSigningKey is a passphrase, Python's jwt_signing_key given as a
	// str. It is stretched with PBKDF2, since a person may have chosen it.
	JWTSigningKey string
	// JWTSigningKeyBytes is the signing key itself, Python's
	// jwt_signing_key given as bytes, used as it is.
	JWTSigningKeyBytes []byte
	// UpstreamClientSecret is the client secret the proxy holds at the
	// upstream identity provider. It is high-entropy, so it is expanded
	// with HKDF rather than stretched.
	UpstreamClientSecret string
	// Logger receives the warning about a passphrase shorter than 12
	// characters. Nil means slog.Default().
	Logger *slog.Logger
}

// DeriveSigningKey returns the HS256 key that an OAuth proxy signs its
// tokens with, as Python FastMCP's OAuthProxy derives it: JWTSigningKey
// through PBKDF2, JWTSigningKeyBytes as given, or else UpstreamClientSecret
// through HKDF. A derived key is the URL-safe base64 text of 32 bytes, and
// that text is the key, so a Go server and a Python server configured the
// same way issue tokens each can verify.
func DeriveSigningKey(opts SigningKeyOptions) ([]byte, error) {
	switch {
	case opts.JWTSigningKey != "" && len(opts.JWTSigningKeyBytes) > 0:
		return nil, errors.New("oauth: set JWTSigningKey or JWTSigningKeyBytes, not both")
	case len(opts.JWTSigningKeyBytes) > 0:
		return opts.JWTSigningKeyBytes, nil
	case opts.JWTSigningKey != "":
		if utf8.RuneCountInString(opts.JWTSigningKey) < minPassphraseLength {
			cmp.Or(opts.Logger, slog.Default()).Warn("jwt_signing_key is less than 12 characters; it is recommended to use a longer string for the key derivation.")
		}
		key, err := encrypted.KeyFromPassphrase(opts.JWTSigningKey, signingKeySalt)
		return []byte(key), err
	case opts.UpstreamClientSecret != "":
		key, err := encrypted.KeyFromSecret(opts.UpstreamClientSecret, signingKeySalt)
		return []byte(key), err
	}
	return nil, errors.New("oauth: a JWT signing key is required when there is no upstream client secret to derive it from")
}

// DeriveStorageKey returns the Fernet key that an OAuth proxy encrypts its
// default store with, derived from its signing key with HKDF, as Python
// FastMCP's OAuthProxy derives it when it is given no client storage. The
// signing key must be UTF-8 text, as Python decodes it to a str first; a
// derived signing key always is.
func DeriveStorageKey(signingKey []byte) (string, error) {
	if len(signingKey) == 0 || !utf8.Valid(signingKey) {
		return "", errors.New("oauth: a storage key can only be derived from a signing key that is UTF-8 text")
	}
	return encrypted.KeyFromSecret(string(signingKey), storageKeySalt)
}

// StorageDirName returns the name of the directory, below
// <home>/oauth-proxy, that holds an OAuth proxy's default store: the first
// 12 hex digits of the SHA-256 of the storage key. Python FastMCP names it
// this way so that two servers with different keys on one machine keep
// separate stores, and a Go server with the same key reads the same one.
func StorageDirName(storageKey string) string {
	sum := sha256.Sum256([]byte(storageKey))
	return hex.EncodeToString(sum[:])[:12]
}
