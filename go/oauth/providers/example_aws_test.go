package providers_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
	"github.com/prefectlabs/fastmcp-go/store"
)

func ExampleNewAWSCognito() {
	// A stand-in for the user pool. Without ConfigURL, NewAWSCognito
	// fetches https://cognito-idp.eu-central-1.amazonaws.com/eu-central-1_XXXXXXXXX/.well-known/openid-configuration.
	pool := authtest.New()
	defer pool.Close()

	proxy, err := providers.NewAWSCognito(context.Background(), providers.AWSCognitoOptions{
		UserPoolID: "eu-central-1_XXXXXXXXX",
		Region:     "eu-central-1",
		ConfigURL:  pool.ConfigurationURL(),
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:     "notes-server",
			UpstreamClientSecret: "notes-server-secret",
			BaseURL:              "http://localhost:8000",
			Store:                store.NewMemory(),
		},
	})
	if err != nil {
		panic(err)
	}
	server := fastmcp.New("notes", fastmcp.WithAuth(proxy))
	_ = server // server.Run serves the MCP endpoint and the proxy's routes.
	fmt.Println(proxy.RequiredScopes())
	// Output: [openid]
}

func ExampleAWSCognitoOptions() {
	pool := authtest.New()
	defer pool.Close()

	proxy, err := providers.NewAWSCognito(context.Background(), providers.AWSCognitoOptions{
		UserPoolID:     "us-east-1_XXXXXXXXX",
		Region:         "us-east-1",
		ConfigURL:      pool.ConfigurationURL(),
		RequiredScopes: []string{"openid", "email"},
		Discovery:      oauth.DiscoveryOptions{Timeout: 5 * time.Second},
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:     "notes-server",
			UpstreamClientSecret: "notes-server-secret",
			BaseURL:              "http://localhost:8000",
			RedirectPath:         "/custom/callback",
			Store:                store.NewMemory(),
		},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(proxy.RequiredScopes())
	// Output: [openid email]
}

// cognitoVerifier verifies pool's tokens issued to the app client
// notes-server.
func cognitoVerifier(pool *authtest.IDP) *providers.AWSCognitoTokenVerifier {
	verifier, err := providers.NewAWSCognitoTokenVerifier(providers.AWSCognitoVerifierOptions{
		JWT: auth.JWTOptions{
			JWKSURI:        pool.JWKSURI(),
			Issuer:         []string{pool.URL},
			RequiredScopes: []string{"openid"},
		},
		ClientIDs: []string{"notes-server"},
	})
	if err != nil {
		panic(err)
	}
	return verifier
}

func ExampleAWSCognitoVerifierOptions() {
	pool := authtest.New()
	defer pool.Close()

	verifier := cognitoVerifier(pool)
	token := pool.Token(map[string]any{"iss": pool.URL, "sub": "alice", "client_id": "another-app", "scope": "openid"})
	_, err := verifier.VerifyToken(context.Background(), token)
	fmt.Println(errors.Is(err, fastmcp.ErrInvalidToken))
	// Output: true
}

func ExampleNewAWSCognitoTokenVerifier() {
	pool := authtest.New()
	defer pool.Close()

	fmt.Println(cognitoVerifier(pool).RequiredScopes())
	// Output: [openid]
}

func ExampleAWSCognitoTokenVerifier() {
	pool := authtest.New()
	defer pool.Close()

	token := pool.Token(map[string]any{
		"iss": pool.URL, "sub": "alice", "client_id": "notes-server", "scope": "openid",
		"username": "alice", "cognito:groups": []string{"editors"}, "token_use": "access",
	})
	verified, err := cognitoVerifier(pool).VerifyToken(context.Background(), token)
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.Claims["username"], verified.Claims["cognito:groups"], len(verified.Claims))
	// Output: alice [editors] 3
}

func ExampleAWSCognitoTokenVerifier_VerifyToken() {
	pool := authtest.New()
	defer pool.Close()

	token := pool.Token(map[string]any{"iss": pool.URL, "sub": "alice", "client_id": "notes-server", "scope": "openid"})
	verified, err := cognitoVerifier(pool).VerifyToken(context.Background(), token)
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.ClientID, verified.Claims["cognito:groups"])
	// Output: notes-server []
}
