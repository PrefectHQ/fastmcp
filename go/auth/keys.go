package auth

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"errors"
	"fmt"
	"math/big"
	"slices"

	"github.com/golang-jwt/jwt/v5"
)

// An algorithm is a JWS algorithm a JWTVerifier accepts: the key type its
// keys have in a JWKS, how it reads a configured key, and the signing
// method that checks a signature.
type algorithm struct {
	kty    string
	method jwt.SigningMethod
}

// pss checks RSASSA-PSS signatures with a salt as long as the hash, the
// only length Python FastMCP's joserfc accepts; golang-jwt's own methods
// accept any salt length.
func pss(m *jwt.SigningMethodRSAPSS) jwt.SigningMethod {
	opts := &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash}
	return &jwt.SigningMethodRSAPSS{SigningMethodRSA: m.SigningMethodRSA, Options: opts, VerifyOptions: opts}
}

// algorithms are the algorithms Python FastMCP's JWTVerifier accepts,
// except Ed448, which Go's standard library cannot verify. Ed25519 is the
// RFC 9864 name of what EdDSA names with an Ed25519 key.
var algorithms = map[string]algorithm{
	"HS256":   {"oct", jwt.SigningMethodHS256},
	"HS384":   {"oct", jwt.SigningMethodHS384},
	"HS512":   {"oct", jwt.SigningMethodHS512},
	"RS256":   {"RSA", jwt.SigningMethodRS256},
	"RS384":   {"RSA", jwt.SigningMethodRS384},
	"RS512":   {"RSA", jwt.SigningMethodRS512},
	"PS256":   {"RSA", pss(jwt.SigningMethodPS256)},
	"PS384":   {"RSA", pss(jwt.SigningMethodPS384)},
	"PS512":   {"RSA", pss(jwt.SigningMethodPS512)},
	"ES256":   {"EC", jwt.SigningMethodES256},
	"ES384":   {"EC", jwt.SigningMethodES384},
	"ES512":   {"EC", jwt.SigningMethodES512},
	"EdDSA":   {"OKP", jwt.SigningMethodEdDSA},
	"Ed25519": {"OKP", jwt.SigningMethodEdDSA},
}

// pemMarkers are what make a configured key look like a PEM public key,
// which an HS* verifier refuses, so a public key is never used as a shared
// secret.
var pemMarkers = []string{
	"-----BEGIN PUBLIC KEY-----",
	"-----BEGIN RSA PUBLIC KEY-----",
	"-----BEGIN EC PUBLIC KEY-----",
	"-----BEGIN CERTIFICATE-----",
}

// staticKey reads a configured key for alg: the shared secret's bytes for
// HS*, and a PEM public key or certificate otherwise.
func staticKey(alg algorithm, key string) (any, error) {
	switch alg.kty {
	case "oct":
		return []byte(key), nil
	case "RSA":
		return jwt.ParseRSAPublicKeyFromPEM([]byte(key))
	case "EC":
		return jwt.ParseECPublicKeyFromPEM([]byte(key))
	}
	return jwt.ParseEdPublicKeyFromPEM([]byte(key))
}

// keyOperations are the key_ops each use allows.
var keyOperations = map[string][]string{
	"sig": {"sign", "verify"},
	"enc": {"encrypt", "decrypt", "wrapKey", "unwrapKey", "deriveKey", "deriveBits"},
}

// jwkParameters are the JWK parameters joserfc checks on every key, with
// the check each value must pass.
var jwkParameters = map[string]func(any) bool{
	"kty":      isString,
	"use":      oneOf("sig", "enc"),
	"key_ops":  oneOf(append(slices.Clone(keyOperations["sig"]), keyOperations["enc"]...)...),
	"alg":      isString,
	"kid":      isString,
	"x5u":      isURL,
	"x5c":      isStringList,
	"x5t":      isString,
	"x5t#S256": isString,
}

// jwkMembers are the members of each key type, which must be strings, and
// how many of them, from the first, a public key requires.
var jwkMembers = map[string]struct {
	names    []string
	required int
}{
	"RSA": {[]string{"n", "e", "d", "p", "q", "dp", "dq", "qi"}, 2},
	"EC":  {[]string{"crv", "x", "y", "d"}, 3},
	"OKP": {[]string{"crv", "x", "d"}, 2},
}

// oneOf returns a check that a value is one of choices, or a list of them.
func oneOf(choices ...string) func(any) bool {
	in := func(value any) bool { s, ok := value.(string); return ok && slices.Contains(choices, s) }
	return func(value any) bool {
		if list, ok := value.([]any); ok {
			return !slices.ContainsFunc(list, func(item any) bool { return !in(item) })
		}
		return in(value)
	}
}

// checkJWK checks a JWK's parameters as joserfc does when it imports one,
// so a key that Python skips is skipped here too.
func checkJWK(raw map[string]any) error {
	for name, check := range jwkParameters {
		if value, ok := raw[name]; ok && !check(value) {
			return fmt.Errorf("the key's %s is not valid", name)
		}
	}
	kty, _ := raw["kty"].(string)
	members := jwkMembers[kty]
	for i, name := range members.names {
		value, ok := raw[name]
		if !ok && i < members.required || ok && !isString(value) {
			return fmt.Errorf("the key's %s is missing or not a string", name)
		}
	}
	if _, ok := raw["oth"]; ok && raw["kty"] == "RSA" {
		return errors.New("the key has other primes, which are not supported")
	}
	use, hasUse := raw["use"]
	ops, hasOps := raw["key_ops"]
	if !hasUse || !hasOps {
		return nil
	}
	// joserfc looks the use up and walks key_ops, so a list use, or a
	// key_ops that is one string, never matches.
	allowed, _ := use.(string)
	list, _ := ops.([]any)
	if _, isString := ops.(string); isString || keyOperations[allowed] == nil {
		return errors.New("the key's use and key_ops do not match")
	}
	for _, op := range list {
		if name, _ := op.(string); !slices.Contains(keyOperations[allowed], name) {
			return errors.New("the key's use and key_ops do not match")
		}
	}
	return nil
}

// jwkKey reads the public key of a JWK whose kty and members are already
// checked: RSA n and e, EC crv, x, and y, or OKP crv Ed25519 and x.
func jwkKey(raw map[string]any) (any, error) {
	field := func(name string) ([]byte, error) {
		text, _ := raw[name].(string)
		return segmentEncoding.DecodeString(text)
	}
	switch raw["kty"] {
	case "RSA":
		n, err := field("n")
		if err != nil {
			return nil, err
		}
		e, err := field("e")
		if err != nil {
			return nil, err
		}
		exponent := new(big.Int).SetBytes(e)
		if !exponent.IsInt64() || exponent.Int64() > 1<<31-1 {
			return nil, errors.New("the RSA exponent is too large")
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(exponent.Int64())}, nil
	case "EC":
		curves := map[any]elliptic.Curve{"P-256": elliptic.P256(), "P-384": elliptic.P384(), "P-521": elliptic.P521()}
		curve, ok := curves[raw["crv"]]
		if !ok {
			return nil, fmt.Errorf("the curve %v is not supported", raw["crv"])
		}
		x, err := field("x")
		if err != nil {
			return nil, err
		}
		y, err := field("y")
		if err != nil {
			return nil, err
		}
		// Python reads each coordinate as an integer, so leading zeros
		// may be missing or extra.
		size := (curve.Params().BitSize + 7) / 8
		x, y = bytes.TrimLeft(x, "\x00"), bytes.TrimLeft(y, "\x00")
		if len(x) > size || len(y) > size {
			return nil, errors.New("the EC key's coordinates are too long")
		}
		point := make([]byte, 1+2*size)
		point[0] = 4
		copy(point[1+size-len(x):], x)
		copy(point[1+2*size-len(y):], y)
		// ParseUncompressedPublicKey checks that the point is on the curve.
		return ecdsa.ParseUncompressedPublicKey(curve, point)
	}
	if raw["crv"] != "Ed25519" {
		return nil, fmt.Errorf("the curve %v is not supported", raw["crv"])
	}
	x, err := field("x")
	if err != nil {
		return nil, err
	}
	if len(x) != ed25519.PublicKeySize {
		return nil, errors.New("the Ed25519 key has the wrong length")
	}
	return ed25519.PublicKey(x), nil
}
