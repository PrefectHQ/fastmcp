// Package ssrf fetches URLs that a client or a token names, such as a JWKS
// or a client metadata document, while refusing addresses inside the
// server's own network. The check runs on the address that is dialed, so a
// DNS answer cannot redirect a fetch to a private address.
//
// The package holds no code yet.
package ssrf
