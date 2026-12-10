// Package auth verifies the bearer tokens that clients send to a server:
// JWT verification against a JWKS, token introspection, static and debug
// verifiers, and MultiAuth, which tries several verifiers in turn.
//
// The package holds no code yet; it is the home of the resource server
// side of authorization in a later release.
package auth
