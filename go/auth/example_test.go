package auth_test

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/golang-jwt/jwt/v5"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
)

// issuerKey is the Ed25519 key that signs the examples' tokens, made from
// a fixed seed so that the examples print the same output on every run.
var issuerKey = ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))

// issuerPEM returns the public half of issuerKey as PEM.
func issuerPEM() string {
	der, err := x509.MarshalPKIXPublicKey(issuerKey.Public())
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

// issue returns a token that issuerKey signs, with key ID key-1.
func issue(claims jwt.MapClaims) string {
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
	token.Header["kid"] = "key-1"
	signed, err := token.SignedString(issuerKey)
	if err != nil {
		panic(err)
	}
	return signed
}

// serveIssuerJWKS serves the public half of issuerKey as a JWKS with key ID kid.
func serveIssuerJWKS(kid string) *httptest.Server {
	x := base64.RawURLEncoding.EncodeToString(issuerKey[ed25519.SeedSize:])
	set := fmt.Sprintf(`{"keys":[{"kty":"OKP","crv":"Ed25519","kid":%q,"x":%q}]}`, kid, x)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, set)
	}))
}

func ExampleNewJWTVerifier() {
	jwks := serveIssuerJWKS("key-1")
	defer jwks.Close()
	verifier, err := auth.NewJWTVerifier(auth.JWTOptions{
		JWKSURI:   jwks.URL,
		Algorithm: "EdDSA",
		Issuer:    []string{"https://login.example.com"},
		Audience:  []string{"https://api.example.com/mcp"},
	})
	if err != nil {
		panic(err)
	}
	token := issue(jwt.MapClaims{
		"iss":   "https://login.example.com",
		"aud":   "https://api.example.com/mcp",
		"sub":   "alice",
		"scope": "notes:read notes:write",
		"exp":   time.Now().Add(time.Hour).Unix(),
	})

	verified, err := verifier.VerifyToken(context.Background(), token)
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.Subject, verified.Scopes)
	// Output: alice [notes:read notes:write]
}

func ExampleNewJWTVerifier_conflict() {
	_, err := auth.NewJWTVerifier(auth.JWTOptions{PublicKey: issuerPEM(), JWKSURI: "https://login.example.com/jwks"})
	fmt.Println(err)
	// Output: auth: provide either PublicKey or JWKSURI, not both
}

func ExampleJWTOptions() {
	opts := auth.JWTOptions{
		PublicKey:      issuerPEM(),
		Algorithm:      "EdDSA",
		Issuer:         []string{"https://login.example.com"},
		RequiredScopes: []string{"notes:read"},
	}
	verifier, err := auth.NewJWTVerifier(opts)
	if err != nil {
		panic(err)
	}

	fmt.Println(verifier.RequiredScopes())
	// Output: [notes:read]
}

func ExampleJWTVerifier() {
	verifier, err := auth.NewJWTVerifier(auth.JWTOptions{PublicKey: issuerPEM(), Algorithm: "EdDSA"})
	if err != nil {
		panic(err)
	}
	expired := issue(jwt.MapClaims{"sub": "alice", "exp": time.Now().Add(-time.Hour).Unix()})

	_, err = verifier.VerifyToken(context.Background(), expired)
	fmt.Println(errors.Is(err, fastmcp.ErrInvalidToken))
	// Output: true
}

func ExampleJWTVerifier_VerifyToken() {
	verifier, err := auth.NewJWTVerifier(auth.JWTOptions{PublicKey: issuerPEM(), Algorithm: "EdDSA"})
	if err != nil {
		panic(err)
	}
	token := issue(jwt.MapClaims{"client_id": "cli", "sub": "alice", "scp": []string{"notes:read"}})

	verified, err := verifier.VerifyToken(context.Background(), token)
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.ClientID, verified.Subject, verified.Scopes)
	// Output: cli alice [notes:read]
}

func ExampleJWTVerifier_SourceDescriptor() {
	verifier, err := auth.NewJWTVerifier(auth.JWTOptions{
		JWKSURI: "https://login.example.com/jwks",
		Issuer:  []string{"https://login.example.com"},
	})
	if err != nil {
		panic(err)
	}

	fmt.Println(verifier.SourceDescriptor())
	// Output: map[issuer:https://login.example.com jwks_uri:https://login.example.com/jwks]
}

// serveIntrospection serves an RFC 7662 endpoint that knows one active
// token.
func serveIntrospection() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, secret, _ := r.BasicAuth(); id != "mcp-server" || secret != "s3cret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.PostFormValue("token") != "opaque-1" {
			_, _ = fmt.Fprint(w, `{"active": false}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"active": true, "client_id": "cli", "sub": "alice", "scope": "notes:read"}`)
	}))
}

func ExampleNewIntrospectionTokenVerifier() {
	endpoint := serveIntrospection()
	defer endpoint.Close()
	verifier, err := auth.NewIntrospectionTokenVerifier(auth.IntrospectionOptions{
		IntrospectionURL: endpoint.URL,
		ClientID:         "mcp-server",
		ClientSecret:     "s3cret",
	})
	if err != nil {
		panic(err)
	}

	verified, err := verifier.VerifyToken(context.Background(), "opaque-1")
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.ClientID, verified.Subject, verified.Scopes)
	// Output: cli alice [notes:read]
}

func ExampleIntrospectionOptions() {
	opts := auth.IntrospectionOptions{
		IntrospectionURL: "https://login.example.com/oauth2/introspect",
		ClientID:         "mcp-server",
		ClientSecret:     "s3cret",
		ClientAuthMethod: auth.ClientSecretPost,
		CacheTTL:         time.Minute,
	}

	_, err := auth.NewIntrospectionTokenVerifier(opts)
	fmt.Println(err)
	// Output: <nil>
}

func ExampleIntrospectionTokenVerifier() {
	endpoint := serveIntrospection()
	defer endpoint.Close()
	verifier, err := auth.NewIntrospectionTokenVerifier(auth.IntrospectionOptions{
		IntrospectionURL: endpoint.URL, ClientID: "mcp-server", ClientSecret: "s3cret",
	})
	if err != nil {
		panic(err)
	}

	_, err = verifier.VerifyToken(context.Background(), "revoked")
	fmt.Println(errors.Is(err, fastmcp.ErrInvalidToken))
	// Output: true
}

func ExampleIntrospectionTokenVerifier_VerifyToken() {
	endpoint := serveIntrospection()
	defer endpoint.Close()
	verifier, err := auth.NewIntrospectionTokenVerifier(auth.IntrospectionOptions{
		IntrospectionURL: endpoint.URL, ClientID: "mcp-server", ClientSecret: "s3cret", RequiredScopes: []string{"notes:write"},
	})
	if err != nil {
		panic(err)
	}

	_, err = verifier.VerifyToken(context.Background(), "opaque-1")
	fmt.Println(err)
	// Output: fastmcp: invalid token: the token lacks the required scope "notes:write"
}

func ExampleIntrospectionTokenVerifier_SourceDescriptor() {
	verifier, err := auth.NewIntrospectionTokenVerifier(auth.IntrospectionOptions{IntrospectionURL: "https://login.example.com/introspect"})
	if err != nil {
		panic(err)
	}

	fmt.Println(verifier.SourceDescriptor())
	// Output: map[introspection_url:https://login.example.com/introspect]
}

func ExampleClientSecretBasic() {
	opts := auth.IntrospectionOptions{
		IntrospectionURL: "https://login.example.com/introspect",
		ClientAuthMethod: auth.ClientSecretBasic,
	}

	fmt.Println(opts.ClientAuthMethod)
	// Output: client_secret_basic
}

func ExampleClientSecretPost() {
	opts := auth.IntrospectionOptions{
		IntrospectionURL: "https://login.example.com/introspect",
		ClientAuthMethod: auth.ClientSecretPost,
	}

	fmt.Println(opts.ClientAuthMethod)
	// Output: client_secret_post
}

func ExampleStaticTokenVerifier() {
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
		"dev-alice": {ClientID: "cli", Subject: "alice", Scopes: []string{"notes:read"}},
	}}
	s := fastmcp.New("notes")

	handler := s.Handler(fastmcp.Auth(verifier))
	fmt.Println(handler != nil)
	// Output: true
}

func ExampleStaticTokenVerifier_VerifyToken() {
	verifier := &auth.StaticTokenVerifier{
		BaseAuthProvider: fastmcp.BaseAuthProvider{Scopes: []string{"notes:write"}},
		Tokens:           map[string]auth.StaticToken{"dev-alice": {ClientID: "cli", Scopes: []string{"notes:read"}}},
	}

	_, err := verifier.VerifyToken(context.Background(), "dev-alice")
	fmt.Println(err)
	// Output: fastmcp: invalid token: the token lacks the required scope "notes:write"
}

func ExampleStaticToken() {
	token := auth.StaticToken{
		ClientID:  "cli",
		Subject:   "alice",
		Scopes:    []string{"notes:read"},
		ExpiresAt: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC),
		Claims:    map[string]any{"tenant": "acme"},
	}
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{"dev-alice": token}}

	verified, err := verifier.VerifyToken(context.Background(), "dev-alice")
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.Claims["tenant"])
	// Output: acme
}

func ExampleDebugTokenVerifier() {
	verifier := &auth.DebugTokenVerifier{GrantedScopes: []string{"notes:read"}}

	verified, err := verifier.VerifyToken(context.Background(), "any-token")
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.ClientID, verified.Scopes)
	// Output: debug-client [notes:read]
}

func ExampleDebugTokenVerifier_VerifyToken() {
	verifier := &auth.DebugTokenVerifier{
		Validate: func(_ context.Context, token string) bool { return len(token) == 32 },
	}

	_, err := verifier.VerifyToken(context.Background(), "too-short")
	fmt.Println(err)
	// Output: fastmcp: invalid token: the token did not validate
}

// jwtVerifier returns a verifier of the examples' tokens from issuer.
func jwtVerifier(issuer string) *auth.JWTVerifier {
	verifier, err := auth.NewJWTVerifier(auth.JWTOptions{PublicKey: issuerPEM(), Algorithm: "EdDSA", Issuer: []string{issuer}})
	if err != nil {
		panic(err)
	}
	return verifier
}

func ExampleNewRemoteAuthProvider() {
	provider, err := auth.NewRemoteAuthProvider(auth.RemoteAuthOptions{
		TokenVerifier:        jwtVerifier("https://login.example.com"),
		AuthorizationServers: []string{"https://login.example.com"},
		BaseURL:              "https://api.example.com",
	})
	if err != nil {
		panic(err)
	}

	fmt.Println(provider.ResourceURL("/mcp"))
	// Output: https://api.example.com/mcp
}

func ExampleRemoteAuthOptions() {
	opts := auth.RemoteAuthOptions{
		TokenVerifier:         jwtVerifier("https://login.example.com"),
		AuthorizationServers:  []string{"https://login.example.com"},
		BaseURL:               "https://api.example.com",
		ScopesSupported:       []string{"notes:read", "notes:write"},
		ResourceName:          "Notes",
		ResourceDocumentation: "https://docs.example.com/notes",
	}

	_, err := auth.NewRemoteAuthProvider(opts)
	fmt.Println(err)
	// Output: <nil>
}

// remoteNotes returns a provider for a notes server at api.example.com.
func remoteNotes(scopes ...string) *auth.RemoteAuthProvider {
	provider, err := auth.NewRemoteAuthProvider(auth.RemoteAuthOptions{
		TokenVerifier: &auth.StaticTokenVerifier{
			BaseAuthProvider: fastmcp.BaseAuthProvider{Scopes: scopes},
			Tokens:           map[string]auth.StaticToken{"dev-alice": {ClientID: "cli", Scopes: scopes}},
		},
		AuthorizationServers: []string{"https://login.example.com"},
		BaseURL:              "https://api.example.com",
	})
	if err != nil {
		panic(err)
	}
	return provider
}

func ExampleRemoteAuthProvider() {
	web := httptest.NewServer(fastmcp.AuthRoutes(remoteNotes("notes:read"), "/mcp"))
	defer web.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, web.URL+"/.well-known/oauth-protected-resource/mcp", nil)
	if err != nil {
		panic(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var metadata map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&metadata); err != nil {
		panic(err)
	}
	fmt.Println(metadata["resource"], metadata["authorization_servers"])
	// Output: https://api.example.com/mcp [https://login.example.com]
}

func ExampleRemoteAuthProvider_VerifyToken() {
	verified, err := remoteNotes().VerifyToken(context.Background(), "dev-alice")
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.ClientID)
	// Output: cli
}

func ExampleRemoteAuthProvider_ScopesSupported() {
	fmt.Println(remoteNotes("notes:read").ScopesSupported())
	// Output: [notes:read]
}

func ExampleRemoteAuthProvider_ChallengeScopes() {
	fmt.Println(remoteNotes("notes:read").ChallengeScopes(nil))
	// Output: [notes:read]
}

func ExampleRemoteAuthProvider_Routes() {
	for _, route := range remoteNotes().Routes("/mcp") {
		fmt.Println(route.Path)
	}
	// Output: /.well-known/oauth-protected-resource/mcp
}

func ExampleRemoteAuthProvider_SourceDescriptor() {
	descriptor := remoteNotes().SourceDescriptor()

	fmt.Println(descriptor["token_verifier"] == auth.SourceID(&auth.StaticTokenVerifier{}))
	// Output: true
}

func ExampleProtectedResourceMetadata() {
	route, err := auth.NewProtectedResourceRoute(auth.ProtectedResourceMetadata{
		Resource:             "https://api.example.com/mcp",
		AuthorizationServers: []string{"https://login.example.com"},
		ScopesSupported:      []string{"notes:read"},
	})
	if err != nil {
		panic(err)
	}

	fmt.Println(route.Path)
	// Output: /.well-known/oauth-protected-resource/mcp
}

func ExampleProtectedResourceMetadata_MarshalJSON() {
	m := auth.ProtectedResourceMetadata{
		Resource:             "https://api.example.com/mcp",
		AuthorizationServers: []string{"https://login.example.com"},
		ResourceName:         "Notes & tasks",
	}

	data, err := m.MarshalJSON()
	if err != nil {
		panic(err)
	}
	fmt.Println(string(data))
	// Output: {"resource":"https://api.example.com/mcp","authorization_servers":["https://login.example.com"],"bearer_methods_supported":["header"],"resource_name":"Notes & tasks"}
}

func ExampleNewProtectedResourceRoute() {
	route, err := auth.NewProtectedResourceRoute(auth.ProtectedResourceMetadata{
		Resource:             "https://api.example.com/",
		AuthorizationServers: []string{"https://login.example.com"},
	})
	if err != nil {
		panic(err)
	}

	fmt.Println(route.Path)
	// Output: /.well-known/oauth-protected-resource
}

func ExampleNewMultiAuth() {
	partner := jwtVerifier("https://partner.example.com")
	multi, err := auth.NewMultiAuth(auth.MultiAuthOptions{
		Verifiers: []auth.Source{
			{ID: "staff", Verifier: &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{"dev-alice": {ClientID: "cli", Subject: "alice"}}}},
			{ID: "partner", Verifier: partner},
		},
	})
	if err != nil {
		panic(err)
	}
	token := issue(jwt.MapClaims{"iss": "https://partner.example.com", "client_id": "etl", "sub": "svc-7"})

	staff, err := multi.VerifyToken(context.Background(), "dev-alice")
	if err != nil {
		panic(err)
	}
	machine, err := multi.VerifyToken(context.Background(), token)
	if err != nil {
		panic(err)
	}
	fmt.Println(staff.ClientID)
	fmt.Println(machine.ClientID, machine.OriginalClientID)
	// Output:
	// ["staff","cli",null,"alice"]
	// ["partner","etl","https://partner.example.com","svc-7"] etl
}

func ExampleMultiAuthOptions() {
	opts := auth.MultiAuthOptions{
		Server:         remoteNotes("notes:read"),
		ServerSourceID: "login",
		Verifiers:      []auth.Source{{Verifier: jwtVerifier("https://partner.example.com")}},
	}

	multi, err := auth.NewMultiAuth(opts)
	if err != nil {
		panic(err)
	}
	fmt.Println(multi.RequiredScopes())
	// Output: [notes:read]
}

// staffAndPartners returns a MultiAuth with a server and one verifier.
func staffAndPartners() *auth.MultiAuth {
	multi, err := auth.NewMultiAuth(auth.MultiAuthOptions{
		Server:    remoteNotes("notes:read"),
		Verifiers: []auth.Source{{ID: "partner", Verifier: jwtVerifier("https://partner.example.com")}},
	})
	if err != nil {
		panic(err)
	}
	return multi
}

func ExampleMultiAuth() {
	s := fastmcp.New("notes")

	handler := s.Handler(fastmcp.Auth(staffAndPartners()))
	fmt.Println(handler != nil)
	// Output: true
}

func ExampleMultiAuth_VerifyToken() {
	_, err := staffAndPartners().VerifyToken(context.Background(), "unknown")
	fmt.Println(errors.Is(err, fastmcp.ErrInvalidToken))
	// Output: true
}

func ExampleMultiAuth_ScopesSupported() {
	fmt.Println(staffAndPartners().ScopesSupported())
	// Output: [notes:read]
}

func ExampleMultiAuth_ChallengeScopes() {
	fmt.Println(staffAndPartners().ChallengeScopes(nil))
	// Output: [notes:read]
}

func ExampleMultiAuth_ResourceURL() {
	fmt.Println(staffAndPartners().ResourceURL("/mcp"))
	// Output: https://api.example.com/mcp
}

func ExampleMultiAuth_Routes() {
	for _, route := range staffAndPartners().Routes("/mcp") {
		fmt.Println(route.Path)
	}
	// Output: /.well-known/oauth-protected-resource/mcp
}

func ExampleSource() {
	source := auth.Source{ID: "partner", Verifier: jwtVerifier("https://partner.example.com")}
	multi, err := auth.NewMultiAuth(auth.MultiAuthOptions{Verifiers: []auth.Source{source}})
	if err != nil {
		panic(err)
	}
	token := issue(jwt.MapClaims{"iss": "https://partner.example.com", "client_id": "etl"})

	verified, err := multi.VerifyToken(context.Background(), token)
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.ClientID)
	// Output: ["partner","etl","https://partner.example.com",null]
}

func ExampleSourceID() {
	verifier := jwtVerifier("https://login.example.com")

	fmt.Println(auth.SourceID(verifier))
	// Output: configured:adb2cb56ff911b3684f4f15b2b14576a45e62aa1d518ac37c9440ab092e97a03
}

// tenantVerifier is a provider whose source ID comes from its tenant.
type tenantVerifier struct {
	auth.DebugTokenVerifier
	tenant string
}

func (v *tenantVerifier) SourceDescriptor() map[string]any {
	return map[string]any{"tenant": v.tenant}
}

func ExampleSourceDescriber() {
	acme := auth.SourceID(&tenantVerifier{tenant: "acme"})
	globex := auth.SourceID(&tenantVerifier{tenant: "globex"})

	fmt.Println(acme != globex)
	// Output: true
}
