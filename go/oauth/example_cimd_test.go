package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/prefectlabs/fastmcp-go/auth/ssrf"
	"github.com/prefectlabs/fastmcp-go/oauth"
)

const exampleDocument = `{
	"client_id": "https://client.example.com/oauth/client.json",
	"client_name": "Example",
	"redirect_uris": ["http://localhost:*/callback"],
	"scope": "read write"
}`

func ExampleParseCIMDDocument() {
	doc, err := oauth.ParseCIMDDocument([]byte(exampleDocument))
	if err != nil {
		panic(err)
	}
	fmt.Println(doc.ClientName, doc.RedirectURIs, doc.TokenEndpointAuthMethod, doc.GrantTypes)
	// Output: Example [http://localhost:*/callback] none [authorization_code]
}

func ExampleCIMDDocument() {
	// A document is public, so it cannot use a shared secret.
	_, err := oauth.ParseCIMDDocument([]byte(`{
		"client_id": "https://client.example.com/oauth/client.json",
		"redirect_uris": ["http://localhost:*/callback"],
		"token_endpoint_auth_method": "client_secret_post"
	}`))
	fmt.Println(errors.Is(err, oauth.ErrInvalidCIMD))
	// Output: true
}

func ExampleCIMDDocument_MarshalJSON() {
	doc, err := oauth.ParseCIMDDocument([]byte(`{
		"client_id": "https://client.example.com/c.json",
		"redirect_uris": ["myapp:/cb"]
	}`))
	if err != nil {
		panic(err)
	}
	out, _ := json.Marshal(doc)
	fmt.Println(string(out))
	// Output: {"client_id":"https://client.example.com/c.json","client_name":null,"client_uri":null,"logo_uri":null,"redirect_uris":["myapp:/cb"],"token_endpoint_auth_method":"none","grant_types":["authorization_code"],"response_types":["code"],"scope":null,"contacts":null,"tos_uri":null,"policy_uri":null,"jwks_uri":null,"jwks":null,"software_id":null,"software_version":null}
}

func ExampleErrInvalidCIMD() {
	_, err := oauth.ParseCIMDDocument([]byte(`{"client_id": "https://client.example.com/c.json", "redirect_uris": []}`))
	fmt.Println(errors.Is(err, oauth.ErrInvalidCIMD))
	// Output: true
}

func ExampleIsCIMDClientID() {
	for _, id := range []string{"https://client.example.com/oauth/client.json", "https://client.example.com/", "client-123"} {
		fmt.Println(id, oauth.IsCIMDClientID(id))
	}
	// Output:
	// https://client.example.com/oauth/client.json true
	// https://client.example.com/ false
	// client-123 false
}

func ExampleCIMDFetcher() {
	// The zero value is ready to use, and shared: it caches documents for
	// every request that names the same client.
	var fetcher oauth.CIMDFetcher
	_, err := fetcher.Fetch(context.Background(), "http://client.example.com/oauth/client.json")
	fmt.Println(errors.Is(err, ssrf.ErrUnsafeURL))
	// Output: true
}

func ExampleCIMDFetcher_Fetch() {
	// Every fetch goes through the ssrf package, which refuses addresses
	// inside the server's network.
	fetcher := &oauth.CIMDFetcher{Timeout: 5 * time.Second}
	_, err := fetcher.Fetch(context.Background(), "https://127.0.0.1/oauth/client.json")
	fmt.Println(errors.Is(err, ssrf.ErrUnsafeURL))
	// Output: true
}

func ExampleNewCIMDManager() {
	m := oauth.NewCIMDManager(oauth.CIMDOptions{
		DefaultScope:            "read",
		ValidScopes:             []string{"read", "write"},
		AllowedRedirectPatterns: oauth.DefaultLocalhostPatterns,
	})
	fmt.Println(m.RestrictScope("read write admin"))
	// Output: read write
}

func ExampleCIMDOptions() {
	// Without ValidScopes, a document's scope is used as it is.
	m := oauth.NewCIMDManager(oauth.CIMDOptions{DefaultScope: "read"})
	fmt.Println(m.RestrictScope("read admin"))
	// Output: read admin
}

func ExampleCIMDManager() {
	m := oauth.NewCIMDManager(oauth.CIMDOptions{})
	fmt.Println(m.IsCIMDClientID("https://client.example.com/oauth/client.json"))
	// Output: true
}

func ExampleCIMDManager_IsCIMDClientID() {
	m := oauth.NewCIMDManager(oauth.CIMDOptions{})
	fmt.Println(m.IsCIMDClientID("0f4b3c1e-registered-client"))
	// Output: false
}

func ExampleCIMDManager_RestrictScope() {
	m := oauth.NewCIMDManager(oauth.CIMDOptions{ValidScopes: []string{"read"}})
	fmt.Printf("%q %q\n", m.RestrictScope("read write"), m.RestrictScope("admin"))
	// Output: "read" ""
}

func ExampleCIMDManager_GetClient() {
	// A document that cannot be fetched resolves to no client; the
	// failure is logged, not returned.
	m := oauth.NewCIMDManager(oauth.CIMDOptions{Logger: slog.New(slog.DiscardHandler)})
	client, err := m.GetClient(context.Background(), "https://127.0.0.1/oauth/client.json")
	fmt.Println(client, err)
	// Output: <nil> <nil>
}

func ExampleCIMDManager_ValidatePrivateKeyJWT() {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	point, _ := key.PublicKey.Bytes()
	jwks, _ := json.Marshal(map[string]any{"keys": []any{map[string]any{
		"kty": "EC", "crv": "P-256", "kid": "k1",
		"x": base64.RawURLEncoding.EncodeToString(point[1:33]),
		"y": base64.RawURLEncoding.EncodeToString(point[33:]),
	}}})
	const (
		clientID      = "https://client.example.com/oauth/client.json"
		privateKeyJWT = "private_key_jwt"
	)
	const audience = "https://server.example.com/token"
	client := &oauth.Client{ClientID: clientID, CIMD: &oauth.CIMDDocument{
		ClientID:                clientID,
		RedirectURIs:            []string{"http://localhost:*/callback"},
		TokenEndpointAuthMethod: privateKeyJWT,
		JWKS:                    jwks,
	}}

	now := time.Now().Unix()
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"iss": clientID, "sub": clientID, "aud": audience,
		"iat": now, "exp": now + 60, "jti": "assertion-1",
	})
	token.Header["kid"] = "k1"
	assertion, _ := token.SignedString(key)

	m := oauth.NewCIMDManager(oauth.CIMDOptions{})
	fmt.Println(m.ValidatePrivateKeyJWT(context.Background(), assertion, client, audience))
	fmt.Println(m.ValidatePrivateKeyJWT(context.Background(), assertion, client, audience))
	// Output:
	// <nil>
	// Assertion replay detected: jti assertion-1 already used
}

func ExampleClientAssertionError() {
	m := oauth.NewCIMDManager(oauth.CIMDOptions{})
	err := m.ValidatePrivateKeyJWT(context.Background(), "not-a-jwt", &oauth.Client{}, "https://server.example.com/token")
	var refusal *oauth.ClientAssertionError
	fmt.Println(errors.As(err, &refusal), refusal.Message)
	// Output: true Client must have CIMD document for private_key_jwt
}

func ExampleClientAssertionError_Error() {
	err := &oauth.ClientAssertionError{Message: "Assertion has expired"}
	fmt.Println("Invalid client assertion: " + err.Error())
	// Output: Invalid client assertion: Assertion has expired
}
