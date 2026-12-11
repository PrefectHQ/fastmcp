package oauth_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store"
)

func ExampleGrantAuthorizationCode() {
	client := oauth.Client{ClientID: "c", GrantTypes: []string{oauth.GrantAuthorizationCode, oauth.GrantRefreshToken}}
	data, _ := json.Marshal(client)
	fmt.Println(string(data))
	// Output:
	// {"response_types":["code"],"grant_types":["authorization_code","refresh_token"],"client_id":"c"}
}

func ExampleGrantRefreshToken() {
	fmt.Println(oauth.GrantRefreshToken)
	// Output:
	// refresh_token
}

func ExampleGrantJWTBearer() {
	fmt.Println(oauth.GrantJWTBearer)
	// Output:
	// urn:ietf:params:oauth:grant-type:jwt-bearer
}

func ExampleClient() {
	client := oauth.Client{
		ClientID:                "client-1",
		RedirectURIs:            []string{"http://localhost:3000/callback"},
		TokenEndpointAuthMethod: "none",
		Scope:                   "read write",
	}
	redirect, err := client.ValidateRedirectURI(nil)
	fmt.Println(redirect, err)
	// Output:
	// http://localhost:3000/callback <nil>
}

func ExampleClient_MarshalJSON() {
	issued := int64(1700000000)
	data, _ := json.Marshal(oauth.Client{ClientID: "client-1", ClientIDIssuedAt: &issued, Contacts: []string{}})
	fmt.Println(string(data))
	// Output:
	// {"response_types":["code"],"contacts":[],"grant_types":["authorization_code","refresh_token"],"client_id":"client-1","client_id_issued_at":1700000000}
}

func ExampleClient_AllowedScopes() {
	fmt.Println((&oauth.Client{Scope: "read write"}).AllowedScopes())
	fmt.Println((&oauth.Client{}).AllowedScopes() == nil)
	// Output:
	// [read write]
	// true
}

func ExampleClient_ValidateScope() {
	client := &oauth.Client{Scope: "read write"}
	requested := "read"
	fmt.Println(client.ValidateScope(&requested))
	wider := "read admin"
	fmt.Println(client.ValidateScope(&wider))
	fmt.Println(client.ValidateScope(nil))
	// Output:
	// [read] <nil>
	// [] oauth: invalid_scope: Client was not registered with scope admin
	// [] <nil>
}

func ExampleClient_ValidateRedirectURI() {
	client := &oauth.Client{RedirectURIs: []string{"http://localhost:3000/a", "http://localhost:3000/b"}}
	other := "http://localhost:3000/c"
	_, err := client.ValidateRedirectURI(&other)
	fmt.Println(err)
	_, err = client.ValidateRedirectURI(nil)
	fmt.Println(err)
	// Output:
	// Redirect URI 'http://localhost:3000/c' not registered for client
	// redirect_uri must be specified unless the client has exactly one registered URI
}

// loopbackPolicy lets a client use its registered loopback redirect URI on
// any port, as a native app's local listener needs.
type loopbackPolicy struct{}

func (loopbackPolicy) ValidateRedirectURI(client *oauth.Client, requested *string) (string, error) {
	if requested != nil && oauth.MatchesRegisteredRedirectURI(*requested, client.RedirectURIs) {
		return *requested, nil
	}
	return oauth.ExactRedirects{}.ValidateRedirectURI(client, requested)
}

func ExampleRedirectPolicy() {
	client := &oauth.Client{RedirectURIs: []string{"http://127.0.0.1:8080/callback"}, RedirectPolicy: loopbackPolicy{}}
	requested := "http://127.0.0.1:53817/callback"
	fmt.Println(client.ValidateRedirectURI(&requested))
	// Output:
	// http://127.0.0.1:53817/callback <nil>
}

func ExampleExactRedirects() {
	client := &oauth.Client{RedirectURIs: []string{"http://127.0.0.1:8080/callback"}, RedirectPolicy: oauth.ExactRedirects{}}
	requested := "http://127.0.0.1:53817/callback"
	_, err := client.ValidateRedirectURI(&requested)
	fmt.Println(err)
	// Output:
	// Redirect URI 'http://127.0.0.1:53817/callback' not registered for client
}

func ExampleExactRedirects_ValidateRedirectURI() {
	client := &oauth.Client{RedirectURIs: []string{"https://app.example.com/cb"}}
	fmt.Println(oauth.ExactRedirects{}.ValidateRedirectURI(client, nil))
	// Output:
	// https://app.example.com/cb <nil>
}

func ExampleInvalidRedirectURIError() {
	_, err := (&oauth.Client{}).ValidateRedirectURI(nil)
	var invalid *oauth.InvalidRedirectURIError
	fmt.Println(errors.As(err, &invalid))
	// Output:
	// true
}

func ExampleInvalidRedirectURIError_Error() {
	fmt.Println((&oauth.InvalidRedirectURIError{Message: "no"}).Error())
	// Output:
	// no
}

// exampleBackend is a store backend with one public client registered.
func exampleBackend() (*oauth.StoreBackend, *oauth.Client) {
	backend := oauth.NewStoreBackend(store.NewMemory(), oauth.StoreBackendOptions{})
	client := &oauth.Client{ClientID: "client-1", RedirectURIs: []string{"http://localhost:3000/callback"}, TokenEndpointAuthMethod: "none", Scope: "read"}
	_ = backend.RegisterClient(context.Background(), client)
	return backend, client
}

// exampleTokens issues a code to the client and redeems it.
func exampleTokens(backend *oauth.StoreBackend, client *oauth.Client) *oauth.Token {
	ctx := context.Background()
	location, _ := backend.Authorize(ctx, client, oauth.AuthorizationParams{RedirectURI: "http://localhost:3000/callback", Scopes: []string{"read"}})
	u, _ := url.Parse(location)
	code, _ := backend.LoadAuthorizationCode(ctx, client, u.Query().Get("code"))
	tokens, _ := backend.ExchangeAuthorizationCode(ctx, client, code)
	return tokens
}

func ExampleAuthorizationParams() {
	backend, client := exampleBackend()
	location, _ := backend.Authorize(context.Background(), client, oauth.AuthorizationParams{
		State:         "xyz",
		Scopes:        []string{"read"},
		CodeChallenge: challengeOf("verifier"),
		RedirectURI:   "http://localhost:3000/callback",
	})
	u, _ := url.Parse(location)
	fmt.Println(u.Host, u.Query().Get("state"), len(u.Query().Get("code")))
	// Output:
	// localhost:3000 xyz 64
}

func ExampleAuthorizationCode() {
	backend, client := exampleBackend()
	location, _ := backend.Authorize(context.Background(), client, oauth.AuthorizationParams{RedirectURI: "http://localhost:3000/callback", Scopes: []string{"read"}})
	u, _ := url.Parse(location)
	code, _ := backend.LoadAuthorizationCode(context.Background(), client, u.Query().Get("code"))
	fmt.Println(code.ClientID, code.Scopes, code.ExpiresAt.After(time.Now()))
	// Output:
	// client-1 [read] true
}

func ExampleRefreshToken() {
	backend, client := exampleBackend()
	tokens := exampleTokens(backend, client)
	refresh, _ := backend.LoadRefreshToken(context.Background(), client, tokens.RefreshToken)
	fmt.Println(refresh.ClientID, refresh.Scopes, refresh.ExpiresAt.IsZero())
	// Output:
	// client-1 [read] true
}

func ExampleIdentityAssertionParams() {
	params := oauth.IdentityAssertionParams{Assertion: "eyJ...", Scopes: []string{"read"}, Resource: "https://api.example.com/mcp"}
	fmt.Println(params.Scopes, params.Resource)
	// Output:
	// [read] https://api.example.com/mcp
}

func ExampleToken() {
	data, _ := json.Marshal(oauth.Token{AccessToken: "at", ExpiresIn: 3600, Scopes: []string{"read"}})
	fmt.Println(string(data))
	// Output:
	// {"access_token":"at","token_type":"Bearer","expires_in":3600,"scope":"read"}
}

func ExampleToken_MarshalJSON() {
	data, _ := oauth.Token{AccessToken: "at"}.MarshalJSON()
	fmt.Println(string(data))
	// Output:
	// {"access_token":"at","token_type":"Bearer"}
}

func ExampleAuthorizeError() {
	err := &oauth.AuthorizeError{Code: "access_denied", Description: "the user said no"}
	fmt.Println(err.Code, err.Description)
	// Output:
	// access_denied the user said no
}

func ExampleAuthorizeError_Error() {
	fmt.Println((&oauth.AuthorizeError{Code: "access_denied"}).Error())
	// Output:
	// oauth: access_denied
}

func ExampleTokenError() {
	backend, client := exampleBackend()
	tokens := exampleTokens(backend, client)
	refresh, _ := backend.LoadRefreshToken(context.Background(), client, tokens.RefreshToken)
	_, err := backend.ExchangeRefreshToken(context.Background(), client, refresh, []string{"admin"})
	var tokenErr *oauth.TokenError
	fmt.Println(errors.As(err, &tokenErr), tokenErr.Code)
	// Output:
	// true invalid_scope
}

func ExampleTokenError_Error() {
	fmt.Println((&oauth.TokenError{Code: "invalid_grant", Description: "expired"}).Error())
	// Output:
	// oauth: invalid_grant: expired
}

func ExampleRegistrationError() {
	var err error = &oauth.RegistrationError{Code: "invalid_redirect_uri", Description: "web clients need https"}
	fmt.Println(err)
	// Output:
	// oauth: invalid_redirect_uri: web clients need https
}

func ExampleRegistrationError_Error() {
	fmt.Println((&oauth.RegistrationError{Code: "invalid_client_metadata", Description: "no"}).Error())
	// Output:
	// oauth: invalid_client_metadata: no
}

func ExampleDefaultAuthorizationCodeLifetime() {
	fmt.Println(oauth.DefaultAuthorizationCodeLifetime, oauth.DefaultAccessTokenLifetime)
	// Output:
	// 5m0s 1h0m0s
}

func ExampleDefaultAccessTokenLifetime() {
	backend, client := exampleBackend()
	fmt.Println(exampleTokens(backend, client).ExpiresIn)
	// Output:
	// 3600
}

func ExampleStoreBackendOptions() {
	backend := oauth.NewStoreBackend(store.NewMemory(), oauth.StoreBackendOptions{
		AccessTokenLifetime:  15 * time.Minute,
		RefreshTokenLifetime: 30 * 24 * time.Hour,
	})
	client := &oauth.Client{ClientID: "client-1", TokenEndpointAuthMethod: "none"}
	_ = backend.RegisterClient(context.Background(), client)
	fmt.Println(exampleTokens(backend, client).ExpiresIn)
	// Output:
	// 900
}

func ExampleStoreBackend() {
	// Two replicas share a store, so a code redeemed through one is gone
	// for the other.
	shared := store.NewMemory()
	first := oauth.NewStoreBackend(shared, oauth.StoreBackendOptions{})
	second := oauth.NewStoreBackend(shared, oauth.StoreBackendOptions{})
	client := &oauth.Client{ClientID: "client-1", TokenEndpointAuthMethod: "none"}
	ctx := context.Background()
	_ = first.RegisterClient(ctx, client)
	location, _ := first.Authorize(ctx, client, oauth.AuthorizationParams{RedirectURI: "http://localhost:3000/callback"})
	u, _ := url.Parse(location)
	code, _ := second.LoadAuthorizationCode(ctx, client, u.Query().Get("code"))
	_, err := second.ExchangeAuthorizationCode(ctx, client, code)
	fmt.Println(err)
	_, err = first.ExchangeAuthorizationCode(ctx, client, code)
	fmt.Println(err)
	// Output:
	// <nil>
	// oauth: invalid_grant: Authorization code not found or already used.
}

func ExampleNewStoreBackend() {
	backend := oauth.NewStoreBackend(store.NewMemory(), oauth.StoreBackendOptions{})
	client, err := backend.GetClient(context.Background(), "unknown")
	fmt.Println(client, err)
	// Output:
	// <nil> <nil>
}

func ExampleStoreBackend_GetClient() {
	backend, _ := exampleBackend()
	client, _ := backend.GetClient(context.Background(), "client-1")
	fmt.Println(client.RedirectURIs)
	// Output:
	// [http://localhost:3000/callback]
}

func ExampleStoreBackend_RegisterClient() {
	backend := oauth.NewStoreBackend(store.NewMemory(), oauth.StoreBackendOptions{})
	_ = backend.RegisterClient(context.Background(), &oauth.Client{ClientID: "client-1", ClientName: "Notes"})
	client, _ := backend.GetClient(context.Background(), "client-1")
	fmt.Println(client.ClientName)
	// Output:
	// Notes
}

func ExampleStoreBackend_Authorize() {
	backend, client := exampleBackend()
	// Scopes the client did not register are left out of the code.
	location, _ := backend.Authorize(context.Background(), client, oauth.AuthorizationParams{RedirectURI: "http://localhost:3000/callback", Scopes: []string{"read", "admin"}})
	u, _ := url.Parse(location)
	code, _ := backend.LoadAuthorizationCode(context.Background(), client, u.Query().Get("code"))
	fmt.Println(code.Scopes)
	// Output:
	// [read]
}

func ExampleStoreBackend_LoadAuthorizationCode() {
	backend, client := exampleBackend()
	code, err := backend.LoadAuthorizationCode(context.Background(), client, "never-issued")
	fmt.Println(code, err)
	// Output:
	// <nil> <nil>
}

func ExampleStoreBackend_ExchangeAuthorizationCode() {
	backend, client := exampleBackend()
	tokens := exampleTokens(backend, client)
	fmt.Println(tokens.Scopes, tokens.ExpiresIn)
	// Output:
	// [read] 3600
}

func ExampleStoreBackend_LoadRefreshToken() {
	backend, client := exampleBackend()
	tokens := exampleTokens(backend, client)
	other := &oauth.Client{ClientID: "client-2"}
	refresh, _ := backend.LoadRefreshToken(context.Background(), other, tokens.RefreshToken)
	fmt.Println(refresh)
	// Output:
	// <nil>
}

func ExampleStoreBackend_ExchangeRefreshToken() {
	backend, client := exampleBackend()
	tokens := exampleTokens(backend, client)
	refresh, _ := backend.LoadRefreshToken(context.Background(), client, tokens.RefreshToken)
	rotated, _ := backend.ExchangeRefreshToken(context.Background(), client, refresh, refresh.Scopes)
	old, _ := backend.LoadAccessToken(context.Background(), tokens.AccessToken)
	fmt.Println(rotated.RefreshToken != tokens.RefreshToken, old)
	// Output:
	// true <nil>
}

func ExampleStoreBackend_LoadAccessToken() {
	backend, client := exampleBackend()
	tokens := exampleTokens(backend, client)
	access, _ := backend.LoadAccessToken(context.Background(), tokens.AccessToken)
	fmt.Println(access.ClientID, access.Scopes)
	// Output:
	// client-1 [read]
}

func ExampleStoreBackend_RevokeAccessToken() {
	backend, client := exampleBackend()
	tokens := exampleTokens(backend, client)
	ctx := context.Background()
	access, _ := backend.LoadAccessToken(ctx, tokens.AccessToken)
	_ = backend.RevokeAccessToken(ctx, access)
	refresh, _ := backend.LoadRefreshToken(ctx, client, tokens.RefreshToken)
	fmt.Println(refresh)
	// Output:
	// <nil>
}

func ExampleStoreBackend_RevokeRefreshToken() {
	backend, client := exampleBackend()
	tokens := exampleTokens(backend, client)
	ctx := context.Background()
	refresh, _ := backend.LoadRefreshToken(ctx, client, tokens.RefreshToken)
	_ = backend.RevokeRefreshToken(ctx, refresh)
	access, _ := backend.LoadAccessToken(ctx, tokens.AccessToken)
	fmt.Println(access)
	// Output:
	// <nil>
}
