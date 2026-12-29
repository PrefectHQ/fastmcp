// Package oauth makes a server its own OAuth authorization server: it
// registers clients, runs the authorization code flow with PKCE, issues
// and refreshes tokens, and verifies them on each MCP request. It ports
// Python FastMCP's OAuthProvider and InMemoryOAuthProvider and the MCP
// Python SDK's authorization handlers, and gives the same answers to the
// same requests.
//
// [NewProvider] serves a [Backend], which decides what an authorization
// request leads to; [NewStoreBackend] keeps clients and tokens in any
// store.Store, and [NewInMemoryProvider] puts the two together for tests
// and development. [CIMDManager] accepts clients whose ID is a client ID
// metadata document URL.
//
// It is a separate module, so that programs that do not use it do not
// require its dependencies.
package oauth
