package oauth_test

import (
	"fmt"

	"github.com/prefectlabs/fastmcp-go/oauth"
)

func ExampleDefaultLocalhostPatterns() {
	fmt.Println(oauth.ValidateRedirectURI("http://localhost:51234/callback", oauth.DefaultLocalhostPatterns))
	fmt.Println(oauth.ValidateRedirectURI("https://evil.example/callback", oauth.DefaultLocalhostPatterns))
	// Output:
	// true
	// false
}

func ExampleIsLoopbackHost() {
	for _, host := range []string{"localhost", "127.0.0.2", "[::1]", "app.localhost", "localhost.evil.com"} {
		fmt.Println(host, oauth.IsLoopbackHost(host))
	}
	// Output:
	// localhost true
	// 127.0.0.2 true
	// [::1] true
	// app.localhost true
	// localhost.evil.com false
}

func ExampleMatchesAllowedPattern() {
	fmt.Println(oauth.MatchesAllowedPattern("https://tenant.example.com/auth/callback", "https://*.example.com/auth/*"))
	// Userinfo cannot put another host in front of a pattern's host.
	fmt.Println(oauth.MatchesAllowedPattern("https://tenant.example.com@evil.example/auth/callback", "https://*.example.com/auth/*"))
	// A browser resolves the dot-segments, which would leave the path.
	fmt.Println(oauth.MatchesAllowedPattern("https://tenant.example.com/auth/../admin", "https://*.example.com/auth/*"))
	// Output:
	// true
	// false
	// false
}

func ExampleRedirectAllowedForApplicationType() {
	fmt.Println(oauth.RedirectAllowedForApplicationType("https://app.example.com/cb", "web"))
	fmt.Println(oauth.RedirectAllowedForApplicationType("http://localhost:3000/cb", "web"))
	fmt.Println(oauth.RedirectAllowedForApplicationType("http://localhost:3000/cb", "native"))
	fmt.Println(oauth.RedirectAllowedForApplicationType("com.example.app:/cb", "native"))
	// Output:
	// true
	// false
	// true
	// true
}

func ExampleValidateRedirectURI() {
	// Nil patterns allow any URI with a safe scheme.
	fmt.Println(oauth.ValidateRedirectURI("https://app.example.com/cb", nil))
	fmt.Println(oauth.ValidateRedirectURI("javascript:alert(1)", nil))
	// Empty patterns allow none.
	fmt.Println(oauth.ValidateRedirectURI("https://app.example.com/cb", []string{}))
	// Output:
	// true
	// false
	// false
}

func ExampleMatchesRegisteredRedirectURI() {
	registered := []string{"http://127.0.0.1:8080/callback"}
	fmt.Println(oauth.MatchesRegisteredRedirectURI("http://127.0.0.1:53817/callback", registered))
	fmt.Println(oauth.MatchesRegisteredRedirectURI("http://127.0.0.1:53817/other", registered))
	// Output:
	// true
	// false
}

func ExampleBuildClientRedirect() {
	fmt.Println(oauth.BuildClientRedirect(
		"http://localhost:3000/callback?keep=1&iss=stale",
		[][2]string{{"code", "abc"}, {"state", "xyz"}},
		"https://auth.example.com/",
	))
	// Output:
	// http://localhost:3000/callback?keep=1&iss=https%3A%2F%2Fauth.example.com%2F&code=abc&state=xyz
}
