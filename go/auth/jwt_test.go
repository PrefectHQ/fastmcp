package auth_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
)

// signer signs tokens with one RSA key, which it publishes as a PEM key,
// for tests that build tokens the fake IDP would not.
type signer struct{ key *rsa.PrivateKey }

func newSigner(t *testing.T) signer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return signer{key}
}

func (s signer) pem(t *testing.T) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(&s.key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

// token signs claims with kid k1.
func (s signer) token(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = "k1"
	signed, err := tok.SignedString(s.key)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func TestNewJWTVerifierRefusesConflictingOptions(t *testing.T) {
	t.Parallel()
	pemKey := newSigner(t).pem(t)
	cases := []struct {
		name string
		opts auth.JWTOptions
	}{
		{"no key", auth.JWTOptions{}},
		{"both keys", auth.JWTOptions{PublicKey: pemKey, JWKSURI: "https://idp.example.com/jwks"}},
		{"ssrf with a client", auth.JWTOptions{JWKSURI: "https://idp.example.com/jwks", SSRFSafe: true, HTTPClient: http.DefaultClient}},
		{"unknown algorithm", auth.JWTOptions{PublicKey: pemKey, Algorithm: "RS1"}},
		{"none", auth.JWTOptions{PublicKey: pemKey, Algorithm: "none"}},
		{"Ed448", auth.JWTOptions{PublicKey: pemKey, Algorithm: "Ed448"}},
		{"hmac with a jwks", auth.JWTOptions{JWKSURI: "https://idp.example.com/jwks", Algorithm: "HS256"}},
		{"hmac with a public key", auth.JWTOptions{PublicKey: pemKey, Algorithm: "HS256"}},
		{"rsa key that is not pem", auth.JWTOptions{PublicKey: "a-secret"}},
		{"ec algorithm with an rsa key", auth.JWTOptions{PublicKey: pemKey, Algorithm: "ES256"}},
		{"eddsa algorithm with an rsa key", auth.JWTOptions{PublicKey: pemKey, Algorithm: "EdDSA"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := auth.NewJWTVerifier(c.opts); err == nil {
				t.Fatal("no error")
			}
		})
	}
}

// claims are valid claims for the verifiers in these tests.
func claims(extra jwt.MapClaims) jwt.MapClaims {
	c := jwt.MapClaims{"sub": "user-1", "client_id": "client-1", "scope": "read", "exp": time.Now().Add(time.Hour).Unix()}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func TestJWTVerifierAllowsThirtySecondsOfClockSkewOnNotBefore(t *testing.T) {
	t.Parallel()
	s := newSigner(t)
	v, err := auth.NewJWTVerifier(auth.JWTOptions{PublicKey: s.pem(t)})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		nbf   time.Duration
		valid bool
	}{
		{"now", 0, true},
		{"20 seconds ahead", 20 * time.Second, true},
		{"a minute ahead", time.Minute, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := v.VerifyToken(t.Context(), s.token(t, claims(jwt.MapClaims{"nbf": time.Now().Add(c.nbf).Unix()})))

			if (err == nil) != c.valid {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// serveBody serves status and body for every request, and returns the
// URL.
func serveBody(t *testing.T, status int, header http.Header, body []byte) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for name, values := range header {
			w.Header()[name] = values
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// newIDP starts a fake identity provider for the length of the test.
func newIDP(t *testing.T) *authtest.IDP {
	t.Helper()
	idp := authtest.New()
	t.Cleanup(idp.Close)
	return idp
}

// jwksVerifier returns a verifier of idp's tokens, with opts' other
// settings.
func jwksVerifier(t *testing.T, idp *authtest.IDP, opts auth.JWTOptions) *auth.JWTVerifier {
	t.Helper()
	opts.JWKSURI = idp.JWKSURI()
	v, err := auth.NewJWTVerifier(opts)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestJWTVerifierRefusesTokensWhenTheIDPFails(t *testing.T) {
	t.Parallel()
	// A slow IDP never answers, so any timeout expires; the others answer
	// at once, so the default timeout never does.
	cases := []struct {
		name   string
		fault  authtest.Fault
		client *http.Client
	}{
		{"server error", authtest.ServerError, nil},
		{"malformed JSON", authtest.MalformedJSON, nil},
		{"unknown key ID", authtest.WrongKeyID, nil},
		{"timeout", authtest.Slow, &http.Client{Timeout: time.Millisecond}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			idp := newIDP(t)
			idp.SetFault(c.fault)
			v := jwksVerifier(t, idp, auth.JWTOptions{HTTPClient: c.client})

			if _, err := v.VerifyToken(t.Context(), idp.Token(claims(nil))); !errors.Is(err, fastmcp.ErrInvalidToken) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestJWTVerifierRefusesTokensWhenTheJWKSCannotBeRead(t *testing.T) {
	t.Parallel()
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	notFound := serveBody(t, http.StatusNotFound, nil, nil)
	redirect := serveBody(t, http.StatusFound, http.Header{"Location": {"https://idp.example.com/jwks"}}, []byte(`{"keys": []}`))
	trailing := serveBody(t, http.StatusOK, nil, []byte(`{"keys": []} x`))
	large := serveBody(t, http.StatusOK, nil, []byte(`{"keys": [], "pad": "`+strings.Repeat("x", 1<<20)+`"}`))
	cases := []struct{ name, uri string }{
		{"not found", notFound},
		{"redirect", redirect},
		{"trailing data", trailing},
		{"too large", large},
		{"unreachable", closed.URL},
		{"not a URL", "http://[::1"},
	}
	token := newIDP(t).Token(claims(nil))
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			v, err := auth.NewJWTVerifier(auth.JWTOptions{JWKSURI: c.uri})
			if err != nil {
				t.Fatal(err)
			}

			_, err = v.VerifyToken(t.Context(), token)

			if !errors.Is(err, fastmcp.ErrInvalidToken) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// TestJWTVerifierFollowsKeyRotation checks that a token signed with a new
// key fetches the JWKS again, and that the keys the IDP stops publishing
// stop verifying once the verifier has fetched the JWKS without them. Each
// unknown key ID fetches, because the test sets no refresh interval.
func TestJWTVerifierFollowsKeyRotation(t *testing.T) {
	t.Parallel()
	idp := newIDP(t)
	v := jwksVerifier(t, idp, auth.JWTOptions{JWKSRefreshInterval: -1})
	verifies := func(token string) bool {
		_, err := v.VerifyToken(t.Context(), token)
		return err == nil
	}
	first := idp.Token(claims(nil))
	got := []bool{verifies(first)}
	idp.Rotate()
	second := idp.Token(claims(nil))
	got = append(got, verifies(second), verifies(first))
	idp.Rotate()
	idp.Retire()
	third := idp.Token(claims(nil))

	got = append(got, verifies(third), verifies(first))

	if want := []bool{true, true, true, true, false}; !slices.Equal(got, want) || idp.Requests(idp.JWKSURI()) != 4 {
		t.Fatalf("got %v after %d fetches, want %v", got, idp.Requests(idp.JWKSURI()), want)
	}
}

func TestJWTVerifierFetchesTheJWKSWithTheGivenClient(t *testing.T) {
	t.Parallel()
	idp := newIDP(t)
	var sent atomic.Int32
	transport := ownTransport(t)
	client := &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		sent.Add(1)
		return transport.RoundTrip(r)
	})}
	v := jwksVerifier(t, idp, auth.JWTOptions{HTTPClient: client})

	got, err := v.VerifyToken(t.Context(), idp.Token(claims(nil)))

	if err != nil || got.ClientID != "client-1" || sent.Load() != 1 || idp.Requests(idp.JWKSURI()) != 1 {
		t.Fatalf("got %+v, %v after %d requests", got, err, sent.Load())
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestJWTVerifierWithSSRFProtectionRefusesAPrivateJWKS clears the setting
// that hands the address checks to a proxy, so the test does not depend on
// the environment it runs in.
func TestJWTVerifierWithSSRFProtectionRefusesAPrivateJWKS(t *testing.T) {
	t.Setenv("FASTMCP_SSRF_TRUST_PROXY", "")
	idp := newIDP(t)
	cases := []string{idp.JWKSURI(), strings.Replace(idp.JWKSURI(), "http://", "https://", 1), "https://10.0.0.1/jwks", "https://[::1]/jwks"}
	for _, c := range cases { //nolint:paralleltest // The parent test sets the environment.
		t.Run(c, func(t *testing.T) {
			v, err := auth.NewJWTVerifier(auth.JWTOptions{JWKSURI: c, SSRFSafe: true})
			if err != nil {
				t.Fatal(err)
			}

			_, err = v.VerifyToken(t.Context(), idp.Token(claims(nil)))

			if !errors.Is(err, fastmcp.ErrInvalidToken) || idp.Requests(idp.JWKSURI()) != 0 {
				t.Fatalf("got %v after %d requests", err, idp.Requests(idp.JWKSURI()))
			}
		})
	}
}

func TestJWTVerifierRefusesMalformedTokens(t *testing.T) {
	t.Parallel()
	s := newSigner(t)
	v, err := auth.NewJWTVerifier(auth.JWTOptions{PublicKey: s.pem(t)})
	if err != nil {
		t.Fatal(err)
	}
	good := strings.Split(s.token(t, claims(nil)), ".")
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`))
	cases := []struct{ name, token string }{
		{"too long", strings.Repeat("a", 129537)},
		{"header too long", strings.Repeat("a", 513) + "." + good[1] + "." + good[2]},
		{"payload too long", good[0] + "." + strings.Repeat("a", 128001) + "." + good[2]},
		{"signature too long", good[0] + "." + good[1] + "." + strings.Repeat("a", 1025)},
		{"header not base64", "!." + good[1] + "." + good[2]},
		{"payload not base64", header + ".!." + good[2]},
		{"signature not base64", header + "." + good[1] + ".!"},
		{"header null", base64.RawURLEncoding.EncodeToString([]byte("null")) + "." + good[1] + "." + good[2]},
		{"claims null", signRaw(t, s, header, base64.RawURLEncoding.EncodeToString([]byte("null")))},
		{"crit names an unknown parameter", signRaw(t, s,
			base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","crit":["zzz"],"zzz":1}`)), good[1])},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := v.VerifyToken(t.Context(), c.token); !errors.Is(err, fastmcp.ErrInvalidToken) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// signRaw signs the segments as they are, so a test can send a token no
// library would build.
func signRaw(t *testing.T, s signer, header, payload string) string {
	t.Helper()
	sig, err := jwt.SigningMethodRS256.Sign(header+"."+payload, s.key)
	if err != nil {
		t.Fatal(err)
	}
	return header + "." + payload + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// TestJWTVerifierRefreshesForAClientThatHangsUp sends the first token,
// which fetches the JWKS, with a context that has already ended, as the
// request of a client that disconnected does. The fetch completes anyway,
// so a later token with the IdP's key verifies without waiting out the
// refresh interval.
func TestJWTVerifierRefreshesForAClientThatHangsUp(t *testing.T) {
	t.Parallel()
	idp := newIDP(t)
	v := jwksVerifier(t, idp, auth.JWTOptions{})
	gone, hangUp := context.WithCancel(t.Context())
	hangUp()
	_, _ = v.VerifyToken(gone, idp.Token(claims(nil)))

	_, err := v.VerifyToken(t.Context(), idp.Token(claims(nil)))

	if err != nil || idp.Requests(idp.JWKSURI()) != 1 {
		t.Fatalf("got %v after %d fetches", err, idp.Requests(idp.JWKSURI()))
	}
}

// TestNewJWTVerifierWarnsWithoutAnAudience checks the warning a verifier
// logs when it accepts a token for any audience, which the MCP
// specification forbids.
func TestNewJWTVerifierWarnsWithoutAnAudience(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		audience []string
		warnings int
	}{
		{"no audience", nil, 1},
		{"an audience", []string{"https://mcp.example.com/mcp"}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, nil))

			_, err := auth.NewJWTVerifier(auth.JWTOptions{
				PublicKey: "a-shared-secret-of-32-bytes-long", Algorithm: "HS256",
				Audience: tc.audience, Logger: logger,
			})

			if err != nil || strings.Count(logs.String(), "level=WARN") != tc.warnings {
				t.Fatalf("got %v and logs %q", err, logs.String())
			}
		})
	}
}

// farFutureExpiries are exp values past what int64 seconds hold, and one
// just inside, which Python accepts as far future expiries.
var farFutureExpiries = []float64{9.3e18, 1e19, 1e20, 1e300, 4e18}

// TestJWTVerifierAcceptsAFarFutureExpiry checks that an exp beyond what
// int64 seconds hold is a far future expiry, as Python reads it, rather
// than a conversion that overflows into the past.
func TestJWTVerifierAcceptsAFarFutureExpiry(t *testing.T) {
	t.Parallel()
	s := newSigner(t)
	v, err := auth.NewJWTVerifier(auth.JWTOptions{PublicKey: s.pem(t), Audience: []string{"mcp"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, exp := range farFutureExpiries {
		t.Run(fmt.Sprint(exp), func(t *testing.T) {
			t.Parallel()

			got, err := v.VerifyToken(t.Context(), s.token(t, jwt.MapClaims{"sub": "u", "aud": "mcp", "exp": exp}))

			if err != nil || !got.ExpiresAt.After(time.Now().AddDate(1000, 0, 0)) {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}
