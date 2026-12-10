// Package oauth makes a server its own OAuth authorization server, or a
// proxy in front of an upstream identity provider: OAuthProxy, OIDCProxy,
// consent, and identity assertion.
//
// It is a separate module, so that programs that do not use it do not
// require its dependencies. The package holds no code yet.
package oauth
