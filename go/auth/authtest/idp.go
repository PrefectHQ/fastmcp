// Package authtest runs a fake identity provider for tests of servers that
// verify bearer tokens: it signs JWTs with any claims, serves its JSON Web
// Key Set, its authorization server metadata, and an RFC 7662 token
// introspection endpoint, rotates its keys, and fails on demand.
package authtest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"

	"github.com/golang-jwt/jwt/v5"

	"github.com/prefectlabs/fastmcp-go/internal/must"
)

// A Fault is how an [IDP] answers requests to its endpoints.
type Fault int

const (
	// Healthy answers every request.
	Healthy Fault = iota
	// ServerError answers every request with 500.
	ServerError
	// MalformedJSON answers every request with 200 and a body that is not
	// JSON.
	MalformedJSON
	// WrongKeyID publishes the keys under key IDs that no token names.
	WrongKeyID
	// Slow answers no request until the client gives up on it or the IDP
	// closes, so a client's timeout always expires, whatever its length.
	Slow
)

// The paths of an IDP's endpoints, below its URL.
const (
	jwksPath          = "/jwks"
	introspectionPath = "/introspect"
	metadataPath      = "/.well-known/oauth-authorization-server"
)

// An IDP is a fake identity provider that serves over HTTP until
// [IDP.Close]. Its methods are safe to call concurrently.
type IDP struct {
	// URL is the IDP's base URL, which is also the issuer its metadata
	// names.
	URL string

	srv *httptest.Server

	mu       sync.Mutex
	keys     []signingKey
	fault    Fault
	client   *[2]string
	active   map[string]map[string]any
	requests map[string]int
}

// signingKey is an RSA key and the key ID that names it.
type signingKey struct {
	id  string
	key *rsa.PrivateKey
}

// New starts an IDP with one signing key. Call [IDP.Close] when done, or
// in a test, t.Cleanup(idp.Close).
func New() *IDP {
	p := &IDP{active: map[string]map[string]any{}, requests: map[string]int{}}
	p.Rotate()
	p.srv = httptest.NewServer(http.HandlerFunc(p.serve))
	p.URL = p.srv.URL
	return p
}

// Close shuts the IDP down. A request that [Slow] holds ends with it.
func (p *IDP) Close() {
	p.srv.CloseClientConnections()
	p.srv.Close()
}

// JWKSURI returns the URL of the JSON Web Key Set.
func (p *IDP) JWKSURI() string { return p.URL + jwksPath }

// IntrospectionURL returns the URL of the RFC 7662 introspection endpoint.
func (p *IDP) IntrospectionURL() string { return p.URL + introspectionPath }

// MetadataURL returns the URL of the RFC 8414 authorization server
// metadata.
func (p *IDP) MetadataURL() string { return p.URL + metadataPath }

// Rotate adds a new signing key, which signs the tokens from now on. The
// JWKS keeps publishing the older keys until [IDP.Retire].
func (p *IDP) Rotate() {
	key := must.Value(rsa.GenerateKey(rand.Reader, 2048))
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys = append([]signingKey{{id: fmt.Sprintf("key-%d", len(p.keys)+1), key: key}}, p.keys...)
}

// Retire stops publishing every key but the one that signs tokens now.
func (p *IDP) Retire() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys = p.keys[:1]
}

// KeyID returns the key ID of the key that signs tokens now.
func (p *IDP) KeyID() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.keys[0].id
}

// PublicKeyPEM returns the public half of the key that signs tokens now,
// for a verifier configured with a static key.
func (p *IDP) PublicKeyPEM() string {
	p.mu.Lock()
	der := must.Value(x509.MarshalPKIXPublicKey(&p.keys[0].key.PublicKey))
	p.mu.Unlock()
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

// Token returns a JWT with exactly claims, signed with RS256 by the key
// that signs tokens now and naming its key ID.
func (p *IDP) Token(claims map[string]any) string {
	p.mu.Lock()
	current := p.keys[0]
	p.mu.Unlock()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims(claims))
	token.Header["kid"] = current.id
	return must.Value(token.SignedString(current.key))
}

// Activate makes the introspection endpoint answer response for token.
// Any other token is inactive, and the endpoint answers {"active": false}.
func (p *IDP) Activate(token string, response map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.active[token] = response
}

// RequireClient makes the introspection endpoint answer 401 unless the
// request authenticates as clientID with secret, in an HTTP Basic
// Authorization header or in the form body.
func (p *IDP) RequireClient(clientID, secret string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.client = &[2]string{clientID, secret}
}

// SetFault makes the IDP answer every later request as fault says.
func (p *IDP) SetFault(fault Fault) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fault = fault
}

// Requests returns how many requests the endpoint at url has received,
// failed ones included.
func (p *IDP) Requests(url string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.requests[url[len(p.URL):]]
}

// serve answers a request to any endpoint.
func (p *IDP) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.requests[r.URL.Path]++
	fault := p.fault
	p.mu.Unlock()
	switch fault {
	case ServerError:
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	case MalformedJSON:
		_, _ = w.Write([]byte("<html>not json</html>"))
		return
	case Healthy, WrongKeyID:
		// These answer below; WrongKeyID changes only the JWKS.
	case Slow:
		// The server notices a closed connection, and cancels the
		// request's context, only once it has read the request body.
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
		return
	}
	var body any
	switch r.URL.Path {
	case jwksPath:
		body = p.jwks(fault == WrongKeyID)
	case metadataPath:
		body = map[string]any{
			"issuer":                 p.URL,
			"authorization_endpoint": p.URL + "/authorize",
			"token_endpoint":         p.URL + "/token",
			"jwks_uri":               p.JWKSURI(),
			"introspection_endpoint": p.IntrospectionURL(),
		}
	case introspectionPath:
		status, response := p.introspect(r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(response)
		return
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// jwks returns the published keys as a JSON Web Key Set, with key IDs no
// token names when wrongKeyID is set.
func (p *IDP) jwks(wrongKeyID bool) map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	keys := []any{}
	for _, k := range p.keys {
		id := k.id
		if wrongKeyID {
			id = "not-" + id
		}
		keys = append(keys, map[string]any{
			"kty": "RSA",
			"use": "sig",
			"alg": "RS256",
			"kid": id,
			"n":   base64.RawURLEncoding.EncodeToString(k.key.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(k.key.E)).Bytes()),
		})
	}
	return map[string]any{"keys": keys}
}

// introspect returns the status and body that answer an introspection
// request.
func (p *IDP) introspect(r *http.Request) (int, map[string]any) {
	id, secret, basic := r.BasicAuth()
	if !basic {
		id, secret = r.PostFormValue("client_id"), r.PostFormValue("client_secret")
	}
	token := r.PostFormValue("token")
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.client != nil && (id != p.client[0] || secret != p.client[1]) {
		return http.StatusUnauthorized, map[string]any{"error": "invalid_client"}
	}
	if response, ok := p.active[token]; ok {
		return http.StatusOK, response
	}
	return http.StatusOK, map[string]any{"active": false}
}
