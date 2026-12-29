package auth

import "net/http"

// ownTransport returns a copy of http.DefaultTransport, with its proxy,
// timeouts, and HTTP/2 settings, for a default client to use alone. Code
// elsewhere in the process that closes the idle connections of
// http.DefaultTransport then does not fail a request about to reuse one.
// A program that replaced http.DefaultTransport with another kind of
// RoundTripper gets that one.
func ownTransport() http.RoundTripper {
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		return t.Clone()
	}
	return http.DefaultTransport
}
