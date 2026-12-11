package oauth_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"math/big"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/prefectlabs/fastmcp-go/oauth"
)

const (
	assertionClientID = "https://client.example.com/oauth/client.json"
	audienceURL       = "https://server.example.com/token"
)

// assertionNow is the time the manager's clock reads. It is far in the
// future, so the JWT verifier, which reads the wall clock, never finds an
// assertion built around it expired.
var assertionNow = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

var testKeys = sync.OnceValue(func() struct {
	ec, otherEC *ecdsa.PrivateKey
	rsa         *rsa.PrivateKey
} {
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	otherEC, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	return struct {
		ec, otherEC *ecdsa.PrivateKey
		rsa         *rsa.PrivateKey
	}{ec, otherEC, rsaKey}
})

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// ecJWK returns the public JWK of an EC key with kid.
func ecJWK(key *ecdsa.PrivateKey, kid string) map[string]any {
	point, _ := key.PublicKey.Bytes()
	return map[string]any{"kty": "EC", "crv": "P-256", "kid": kid, "x": b64(point[1:33]), "y": b64(point[33:])}
}

func rsaJWK(key *rsa.PrivateKey, kid string) map[string]any {
	return map[string]any{"kty": "RSA", "kid": kid, "n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes())}
}

func jwksOf(keys ...any) string {
	data, _ := json.Marshal(map[string]any{"keys": keys})
	return string(data)
}

// claims returns an assertion's claims, valid for the test client, with
// edits applied; a nil value removes the claim.
func claims(jti string, edits map[string]any) jwt.MapClaims {
	c := jwt.MapClaims{
		"iss": assertionClientID,
		"sub": assertionClientID,
		"aud": audienceURL,
		"iat": assertionNow.Unix(),
		"exp": assertionNow.Unix() + 60,
		"jti": jti,
	}
	for k, v := range edits {
		if v == nil {
			delete(c, k)
			continue
		}
		c[k] = v
	}
	return c
}

func sign(method jwt.SigningMethod, key any, kid string, c jwt.MapClaims) string {
	token := jwt.NewWithClaims(method, c)
	if kid != "" {
		token.Header["kid"] = kid
	}
	signed, err := token.SignedString(key)
	if err != nil {
		panic(err)
	}
	return signed
}

func signEC(jti string, edits map[string]any) string {
	return sign(jwt.SigningMethodES256, testKeys().ec, "k1", claims(jti, edits))
}

func assertionClient(jwks, method string) *oauth.Client {
	return &oauth.Client{ClientID: assertionClientID, CIMD: &oauth.CIMDDocument{
		ClientID:                assertionClientID,
		RedirectURIs:            []string{"http://localhost:*/callback"},
		TokenEndpointAuthMethod: method,
		JWKS:                    json.RawMessage(jwks),
	}}
}

func newAssertionManager() *oauth.CIMDManager {
	return oauth.NewCIMDManager(oauth.CIMDOptions{Now: func() time.Time { return assertionNow }})
}

// rawJWT builds a token from a header and payload as written, unsigned.
func rawJWT(header, payload string) string {
	return b64([]byte(header)) + "." + b64([]byte(payload)) + ".c2ln"
}

func TestValidatePrivateKeyJWTAppliesPythonsRules(t *testing.T) {
	t.Parallel()
	now := assertionNow.Unix()
	ecKeys := jwksOf(ecJWK(testKeys().ec, "k1"))
	cases := map[string]struct {
		jwks      string
		assertion func(jti string) string
		want      string
	}{
		"valid": {assertion: func(jti string) string { return signEC(jti, nil) }},
		"valid within the clock skew": {assertion: func(jti string) string {
			return signEC(jti, map[string]any{"exp": now - 29, "iat": now - 60})
		}},
		"no iat and exp at the limit": {assertion: func(jti string) string {
			return signEC(jti, map[string]any{"iat": nil, "exp": now + 300})
		}},
		"iat of zero reads as none": {assertion: func(jti string) string {
			return signEC(jti, map[string]any{"iat": 0, "exp": now + 301})
		}, want: "Assertion exp too far in future (max 300s)"},
		"RS256": {
			jwks:      jwksOf(rsaJWK(testKeys().rsa, "r1")),
			assertion: func(jti string) string { return sign(jwt.SigningMethodRS256, testKeys().rsa, "r1", claims(jti, nil)) },
		},
		"PS256": {
			jwks:      jwksOf(rsaJWK(testKeys().rsa, "r1")),
			assertion: func(jti string) string { return sign(jwt.SigningMethodPS256, testKeys().rsa, "r1", claims(jti, nil)) },
		},
		"an unmatched kid with a single key": {assertion: func(jti string) string {
			return sign(jwt.SigningMethodES256, testKeys().ec, "other", claims(jti, nil))
		}},
		"the kid picks the key": {
			jwks:      jwksOf(ecJWK(testKeys().otherEC, "k0"), ecJWK(testKeys().ec, "k1")),
			assertion: func(jti string) string { return signEC(jti, nil) },
		},
		"not a JWT":            {assertion: func(string) string { return "abc" }, want: "Invalid JWT assertion: not a JWT"},
		"header not base64url": {assertion: func(string) string { return "!!.e30.c2ln" }, want: "Invalid JWT assertion: the header is not base64url"},
		"header not an object": {assertion: func(string) string { return rawJWT(`[]`, `{}`) }, want: "Invalid JWT assertion: the header is not a JSON object"},
		"no alg":               {assertion: func(string) string { return rawJWT(`{"typ":"JWT"}`, `{}`) }, want: "Unsupported assertion algorithm: None"},
		"alg not a string":     {assertion: func(string) string { return rawJWT(`{"alg":5}`, `{}`) }, want: "Unsupported assertion algorithm: 5"},
		"HS256": {assertion: func(jti string) string {
			return sign(jwt.SigningMethodHS256, []byte("secret"), "", claims(jti, nil))
		}, want: "Unsupported assertion algorithm: 'HS256'"},
		"signed by another key": {assertion: func(jti string) string {
			return sign(jwt.SigningMethodES256, testKeys().otherEC, "k1", claims(jti, nil))
		}, want: "Invalid JWT assertion"},
		"another issuer": {assertion: func(jti string) string {
			return signEC(jti, map[string]any{"iss": "https://other.example.com/c.json"})
		}, want: "Invalid JWT assertion"},
		"another audience": {assertion: func(jti string) string {
			return signEC(jti, map[string]any{"aud": "https://other.example.com/token"})
		}, want: "Invalid JWT assertion"},
		"a key of the wrong type for the algorithm": {
			jwks:      jwksOf(rsaJWK(testKeys().rsa, "k1")),
			assertion: func(jti string) string { return signEC(jti, nil) },
			want:      "Invalid JWT assertion",
		},
		"no exp":            {assertion: func(jti string) string { return signEC(jti, map[string]any{"exp": nil}) }, want: "Assertion must include exp claim"},
		"expired":           {assertion: func(jti string) string { return signEC(jti, map[string]any{"exp": now - 31}) }, want: "Assertion has expired"},
		"iat in the future": {assertion: func(jti string) string { return signEC(jti, map[string]any{"iat": now + 31}) }, want: "Assertion iat is in the future"},
		"too long a lifetime": {assertion: func(jti string) string {
			return signEC(jti, map[string]any{"exp": now + 301, "iat": now})
		}, want: "Assertion lifetime too long: 301s (max 300s)"},
		"iat not a number": {assertion: func(jti string) string { return signEC(jti, map[string]any{"iat": "x"}) }, want: "Assertion iat must be a number"},
		"no iat and exp too far": {assertion: func(jti string) string {
			return signEC(jti, map[string]any{"iat": nil, "exp": now + 301})
		}, want: "Assertion exp too far in future (max 300s)"},
		"another subject": {assertion: func(jti string) string {
			return signEC(jti, map[string]any{"sub": "someone"})
		}, want: "Assertion sub claim must be " + assertionClientID},
		"iat true reads as 1": {
			assertion: func(jti string) string { return signEC(jti, map[string]any{"iat": true}) },
			want:      "Assertion lifetime too long: " + strconv.FormatInt(now+59, 10) + "s (max 300s)",
		},
		"iat false reads as none": {assertion: func(jti string) string { return signEC(jti, map[string]any{"iat": false}) }},
		"jti a list":              {assertion: func(string) string { return signEC("", map[string]any{"jti": []string{"a"}}) }, want: "Assertion jti claim must be a string"},
		"jti an empty object":     {assertion: func(string) string { return signEC("", map[string]any{"jti": map[string]any{}}) }, want: "Assertion must include jti claim"},
		"no jti":                  {assertion: func(string) string { return signEC("", nil) }, want: "Assertion must include jti claim"},
		"jti not a string":        {assertion: func(string) string { return signEC("", map[string]any{"jti": 5}) }, want: "Assertion jti claim must be a string"},
		"no keys":                 {jwks: `{}`, assertion: func(jti string) string { return signEC(jti, nil) }, want: "CIMD document must have jwks_uri or jwks for private_key_jwt"},
		"an empty key list":       {jwks: `{"keys": []}`, assertion: func(jti string) string { return signEC(jti, nil) }, want: "JWKS document contains no keys"},
		"keys not a list":         {jwks: `{"keys": "k1"}`, assertion: func(jti string) string { return signEC(jti, nil) }, want: "JWKS document contains no keys"},
		"no key with the kid": {
			jwks:      jwksOf(ecJWK(testKeys().otherEC, "k0"), ecJWK(testKeys().otherEC, "k2")),
			assertion: func(jti string) string { return signEC(jti, nil) },
			want:      "No matching key found for kid=k1 in JWKS",
		},
		"no kid and two keys": {
			jwks:      jwksOf(ecJWK(testKeys().ec, "k0"), ecJWK(testKeys().ec, "k2")),
			assertion: func(jti string) string { return sign(jwt.SigningMethodES256, testKeys().ec, "", claims(jti, nil)) },
			want:      "No matching key found for kid=None in JWKS",
		},
		"a key that is not an object": {jwks: `{"keys": [5]}`, assertion: func(jti string) string { return signEC(jti, nil) }, want: "Failed to convert JWK to PEM: the key type is not supported"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := assertionClient(cmpOr(c.jwks, ecKeys), "private_key_jwt")
			err := newAssertionManager().ValidatePrivateKeyJWT(t.Context(), c.assertion(name), client, audienceURL)
			checkAssertionError(t, err, c.want)
		})
	}
}

func cmpOr(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// checkAssertionError checks that err is nil when want is "", and
// otherwise a ClientAssertionError that says want.
func checkAssertionError(t *testing.T, err error, want string) {
	t.Helper()
	if want == "" {
		if err != nil {
			t.Errorf("ValidatePrivateKeyJWT = %v, want nil", err)
		}
		return
	}
	refusal, ok := errors.AsType[*oauth.ClientAssertionError](err)
	if !ok || refusal.Message != want {
		t.Errorf("ValidatePrivateKeyJWT = %v, want %q", err, want)
	}
}

func TestValidatePrivateKeyJWTReadsTheJWKAsPythonDoes(t *testing.T) {
	t.Parallel()
	ec := ecJWK(testKeys().ec, "k1")
	rsaKey := rsaJWK(testKeys().rsa, "k1")
	with := func(jwk, edits map[string]any) string {
		edited := maps.Clone(jwk)
		for k, v := range edits {
			if v == nil {
				delete(edited, k)
				continue
			}
			edited[k] = v
		}
		return jwksOf(edited)
	}
	tooLong := b64(append([]byte{1}, make([]byte, 32)...))
	cases := map[string]struct{ jwks, want string }{
		"an oct key":       {jwksOf(map[string]any{"kty": "oct", "k": "c2VjcmV0"}), "the key type is not supported"},
		"RSA without n":    {with(rsaKey, map[string]any{"n": nil}), "the key's n is missing"},
		"RSA without e":    {with(rsaKey, map[string]any{"e": nil}), "the key's e is missing"},
		"RSA e not base64": {with(rsaKey, map[string]any{"e": "!!"}), "the key's e is not base64url"},
		"RSA e of 1":       {with(rsaKey, map[string]any{"e": "AQ"}), "the RSA key is not valid"},
		"an unknown curve": {with(ec, map[string]any{"crv": "P-999"}), "the curve is not supported"},
		"EC without x":     {with(ec, map[string]any{"x": nil}), "the key's x is missing"},
		"EC without y":     {with(ec, map[string]any{"y": nil}), "the key's y is missing"},
		"EC x too long":    {with(ec, map[string]any{"x": tooLong}), "the EC key's coordinates are too long"},
		"EC off the curve": {with(ec, map[string]any{"y": b64([]byte{1})}), "the EC point is not on the curve"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := assertionClient(c.jwks, "private_key_jwt")
			err := newAssertionManager().ValidatePrivateKeyJWT(t.Context(), signEC(name, nil), client, audienceURL)
			checkAssertionError(t, err, "Failed to convert JWK to PEM: "+c.want)
		})
	}
}

func TestValidatePrivateKeyJWTAcceptsAPaddedOrShortCoordinate(t *testing.T) {
	t.Parallel()
	// Python reads each coordinate as an integer, so a coordinate with an
	// extra leading zero byte names the same key.
	jwk := ecJWK(testKeys().ec, "k1")
	text, _ := jwk["x"].(string)
	x, _ := base64.RawURLEncoding.DecodeString(text)
	jwk["x"] = b64(append([]byte{0}, x...))
	client := assertionClient(jwksOf(jwk), "private_key_jwt")
	err := newAssertionManager().ValidatePrivateKeyJWT(t.Context(), signEC("padded", nil), client, audienceURL)
	checkAssertionError(t, err, "")
}

func TestValidatePrivateKeyJWTRefusesAReplay(t *testing.T) {
	t.Parallel()
	m := newAssertionManager()
	client := assertionClient(jwksOf(ecJWK(testKeys().ec, "k1")), "private_key_jwt")
	assertion := signEC("once", nil)
	checkAssertionError(t, m.ValidatePrivateKeyJWT(t.Context(), assertion, client, audienceURL), "")
	checkAssertionError(t, m.ValidatePrivateKeyJWT(t.Context(), assertion, client, audienceURL), "Assertion replay detected: jti once already used")
}

func TestValidatePrivateKeyJWTKeepsJTIsPerClient(t *testing.T) {
	t.Parallel()
	m := newAssertionManager()
	jwks := jwksOf(ecJWK(testKeys().ec, "k1"))
	first := assertionClient(jwks, "private_key_jwt")
	second := assertionClient(jwks, "private_key_jwt")
	second.ClientID = "https://second.example.com/client.json"
	checkAssertionError(t, m.ValidatePrivateKeyJWT(t.Context(), signEC("shared", nil), first, audienceURL), "")
	other := sign(jwt.SigningMethodES256, testKeys().ec, "k1", claims("shared", map[string]any{"iss": second.ClientID, "sub": second.ClientID}))
	checkAssertionError(t, m.ValidatePrivateKeyJWT(t.Context(), other, second, audienceURL), "")
}

func TestValidatePrivateKeyJWTNeedsAPrivateKeyJWTDocument(t *testing.T) {
	t.Parallel()
	jwks := jwksOf(ecJWK(testKeys().ec, "k1"))
	cases := map[string]struct {
		client *oauth.Client
		want   string
	}{
		"no client":       {nil, "Client must have CIMD document for private_key_jwt"},
		"no document":     {&oauth.Client{ClientID: assertionClientID}, "Client must have CIMD document for private_key_jwt"},
		"a public client": {assertionClient(jwks, "none"), "CIMD document must specify private_key_jwt auth method"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := newAssertionManager().ValidatePrivateKeyJWT(t.Context(), signEC(name, nil), c.client, audienceURL)
			checkAssertionError(t, err, c.want)
		})
	}
}

func TestValidatePrivateKeyJWTFetchesTheJWKSURIThroughTheSSRFFetcher(t *testing.T) {
	t.Parallel()
	client := assertionClient("", "private_key_jwt")
	client.CIMD.JWKSURI = "https://127.0.0.1/jwks"
	err := newAssertionManager().ValidatePrivateKeyJWT(t.Context(), signEC("loopback", nil), client, audienceURL)
	checkAssertionError(t, err, "Invalid JWT assertion")
}

func TestRestrictScopeKeepsOnlyValidScopes(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		valid       []string
		scope, want string
	}{
		"no allowlist":    {nil, "read admin", "read admin"},
		"some allowed":    {[]string{"read", "write"}, "read admin write", "read write"},
		"none allowed":    {[]string{"read"}, "admin", ""},
		"an empty list":   {[]string{}, "read", ""},
		"repeated spaces": {[]string{"read", "write"}, "read  write", "read write"},
		"an empty scope":  {[]string{"read"}, "", ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := oauth.NewCIMDManager(oauth.CIMDOptions{ValidScopes: c.valid})
			if got := m.RestrictScope(c.scope); got != c.want {
				t.Errorf("RestrictScope(%q) = %q, want %q", c.scope, got, c.want)
			}
		})
	}
}

func TestCIMDManagerIsCIMDClientID(t *testing.T) {
	t.Parallel()
	m := oauth.NewCIMDManager(oauth.CIMDOptions{})
	if !m.IsCIMDClientID(assertionClientID) || m.IsCIMDClientID("client-123") {
		t.Error("IsCIMDClientID does not follow oauth.IsCIMDClientID")
	}
}
