// Package auth verifies the bearer tokens that clients send to a server,
// the resource server side of MCP authorization. Each verifier is a
// [fastmcp.AuthProvider], which [fastmcp.Auth] puts in front of the
// server's HTTP handler:
//
//   - [JWTVerifier] verifies JWTs with a static key or a JWKS.
//   - [IntrospectionTokenVerifier] asks an RFC 7662 endpoint about opaque
//     tokens.
//   - [RemoteAuthProvider] adds the RFC 9728 protected resource metadata
//     that tells a client which authorization server issues its tokens.
//   - [MultiAuth] accepts tokens from several sources.
//   - [StaticTokenVerifier] and [DebugTokenVerifier] are for development
//     and tests.
//
// The verifiers follow Python FastMCP's rules, and the package's tests
// replay tokens and requests that Python FastMCP judged, so a token that
// one accepts the other accepts too. The ssrf subpackage fetches URLs that
// come from untrusted input without reaching private addresses.
package auth
