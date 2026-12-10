package authtest_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
)

// jwksVerifier returns a verifier of idp's tokens that fetches its JWKS on
// every unknown key ID.
func jwksVerifier(idp *authtest.IDP) *auth.JWTVerifier {
	v, err := auth.NewJWTVerifier(auth.JWTOptions{
		JWKSURI:             idp.JWKSURI(),
		Issuer:              []string{idp.URL},
		JWKSRefreshInterval: -1,
	})
	if err != nil {
		panic(err)
	}
	return v
}

// verify reports what v makes of token: the subject, or why it refused.
func verify(v fastmcp.AuthProvider, token string) string {
	got, err := v.VerifyToken(context.Background(), token)
	if errors.Is(err, fastmcp.ErrInvalidToken) {
		return "refused"
	}
	if err != nil {
		return err.Error()
	}
	return got.Subject
}

func ExampleNew() {
	idp := authtest.New()
	defer idp.Close()

	token := idp.Token(map[string]any{"iss": idp.URL, "sub": "alice", "exp": time.Now().Add(time.Hour).Unix()})
	fmt.Println(verify(jwksVerifier(idp), token))
	// Output: alice
}

func ExampleIDP() {
	idp := authtest.New()
	defer idp.Close()
	v := jwksVerifier(idp)

	fmt.Println(verify(v, idp.Token(map[string]any{"iss": "https://evil.example", "sub": "alice"})))
	// Output: refused
}

func ExampleIDP_Close() {
	idp := authtest.New()
	v := jwksVerifier(idp)
	idp.Close()

	fmt.Println(verify(v, idp.Token(map[string]any{"iss": idp.URL, "sub": "alice"})))
	// Output: refused
}

func ExampleIDP_Token() {
	idp := authtest.New()
	defer idp.Close()

	token := idp.Token(map[string]any{"iss": idp.URL, "sub": "alice", "scope": "notes:read", "tenant": "acme"})
	got, err := jwksVerifier(idp).VerifyToken(context.Background(), token)
	if err != nil {
		panic(err)
	}
	fmt.Println(got.Scopes, got.Claims["tenant"])
	// Output: [notes:read] acme
}

func ExampleIDP_JWKSURI() {
	idp := authtest.New()
	defer idp.Close()
	v := jwksVerifier(idp)

	_ = verify(v, idp.Token(map[string]any{"iss": idp.URL, "sub": "alice"}))
	fmt.Println(idp.Requests(idp.JWKSURI()))
	// Output: 1
}

func ExampleIDP_Rotate() {
	idp := authtest.New()
	defer idp.Close()
	v := jwksVerifier(idp)
	before := idp.Token(map[string]any{"iss": idp.URL, "sub": "alice"})
	fmt.Println(verify(v, before))

	idp.Rotate()
	after := idp.Token(map[string]any{"iss": idp.URL, "sub": "bob"})
	fmt.Println(verify(v, after), verify(v, before))
	// Output:
	// alice
	// bob alice
}

func ExampleIDP_Retire() {
	idp := authtest.New()
	defer idp.Close()
	before := idp.Token(map[string]any{"iss": idp.URL, "sub": "alice"})

	idp.Rotate()
	idp.Retire()
	fmt.Println(verify(jwksVerifier(idp), before))
	// Output: refused
}

func ExampleIDP_KeyID() {
	idp := authtest.New()
	defer idp.Close()
	first := idp.KeyID()

	idp.Rotate()
	fmt.Println(first, idp.KeyID())
	// Output: key-1 key-2
}

func ExampleIDP_PublicKeyPEM() {
	idp := authtest.New()
	defer idp.Close()
	v, err := auth.NewJWTVerifier(auth.JWTOptions{PublicKey: idp.PublicKeyPEM()})
	if err != nil {
		panic(err)
	}

	fmt.Println(verify(v, idp.Token(map[string]any{"sub": "alice"})))
	// Output: alice
}

// introspectionVerifier returns a verifier that asks idp about tokens as
// client mcp-server.
func introspectionVerifier(idp *authtest.IDP) *auth.IntrospectionTokenVerifier {
	v, err := auth.NewIntrospectionTokenVerifier(auth.IntrospectionOptions{
		IntrospectionURL: idp.IntrospectionURL(),
		ClientID:         "mcp-server",
		ClientSecret:     "s3cret",
	})
	if err != nil {
		panic(err)
	}
	return v
}

func ExampleIDP_IntrospectionURL() {
	idp := authtest.New()
	defer idp.Close()
	idp.Activate("opaque-1", map[string]any{"active": true, "client_id": "cli", "sub": "alice"})

	fmt.Println(verify(introspectionVerifier(idp), "opaque-1"), verify(introspectionVerifier(idp), "opaque-2"))
	// Output: alice refused
}

func ExampleIDP_Activate() {
	idp := authtest.New()
	defer idp.Close()
	idp.Activate("opaque-1", map[string]any{"active": true, "client_id": "cli", "sub": "alice", "scope": "notes:read"})

	got, err := introspectionVerifier(idp).VerifyToken(context.Background(), "opaque-1")
	if err != nil {
		panic(err)
	}
	fmt.Println(got.ClientID, got.Scopes)
	// Output: cli [notes:read]
}

func ExampleIDP_RequireClient() {
	idp := authtest.New()
	defer idp.Close()
	idp.Activate("opaque-1", map[string]any{"active": true, "sub": "alice"})
	idp.RequireClient("another-server", "other-secret")

	fmt.Println(verify(introspectionVerifier(idp), "opaque-1"))
	// Output: refused
}

func ExampleIDP_MetadataURL() {
	idp := authtest.New()
	defer idp.Close()

	resp, err := http.Get(idp.MetadataURL()) //nolint:noctx // A short example.
	if err != nil {
		panic(err)
	}
	_ = resp.Body.Close()
	fmt.Println(resp.Status, resp.Header.Get("Content-Type"))
	// Output: 200 OK application/json
}

func ExampleIDP_SetFault() {
	idp := authtest.New()
	defer idp.Close()
	idp.SetFault(authtest.ServerError)

	fmt.Println(verify(jwksVerifier(idp), idp.Token(map[string]any{"iss": idp.URL, "sub": "alice"})))
	// Output: refused
}

func ExampleIDP_Requests() {
	idp := authtest.New()
	defer idp.Close()
	idp.SetFault(authtest.ServerError)
	v := jwksVerifier(idp)

	for range 3 {
		_ = verify(v, idp.Token(map[string]any{"iss": idp.URL, "sub": "alice"}))
	}
	fmt.Println(idp.Requests(idp.JWKSURI()), idp.Requests(idp.IntrospectionURL()))
	// Output: 3 0
}

func ExampleFault() {
	idp := authtest.New()
	defer idp.Close()
	v := jwksVerifier(idp)
	token := idp.Token(map[string]any{"iss": idp.URL, "sub": "alice"})

	for _, fault := range []authtest.Fault{authtest.MalformedJSON, authtest.Healthy} {
		idp.SetFault(fault)
		fmt.Println(verify(v, token))
	}
	// Output:
	// refused
	// alice
}

func ExampleHealthy() {
	idp := authtest.New()
	defer idp.Close()
	idp.SetFault(authtest.Healthy)

	fmt.Println(verify(jwksVerifier(idp), idp.Token(map[string]any{"iss": idp.URL, "sub": "alice"})))
	// Output: alice
}

func ExampleServerError() {
	idp := authtest.New()
	defer idp.Close()
	idp.SetFault(authtest.ServerError)

	fmt.Println(verify(introspectionVerifier(idp), "opaque-1"))
	// Output: refused
}

func ExampleMalformedJSON() {
	idp := authtest.New()
	defer idp.Close()
	idp.Activate("opaque-1", map[string]any{"active": true, "sub": "alice"})
	idp.SetFault(authtest.MalformedJSON)

	fmt.Println(verify(introspectionVerifier(idp), "opaque-1"))
	// Output: refused
}

func ExampleWrongKeyID() {
	idp := authtest.New()
	defer idp.Close()
	idp.SetFault(authtest.WrongKeyID)

	fmt.Println(verify(jwksVerifier(idp), idp.Token(map[string]any{"sub": "alice"})))
	// Output: refused
}

func ExampleSlow() {
	idp := authtest.New()
	defer idp.Close()
	idp.Activate("opaque-1", map[string]any{"active": true, "sub": "alice"})
	idp.SetFault(authtest.Slow)
	v, err := auth.NewIntrospectionTokenVerifier(auth.IntrospectionOptions{
		IntrospectionURL: idp.IntrospectionURL(),
		Timeout:          time.Millisecond,
	})
	if err != nil {
		panic(err)
	}

	fmt.Println(verify(v, "opaque-1"))
	// Output: refused
}
