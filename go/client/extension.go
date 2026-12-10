package client

import "github.com/modelcontextprotocol/go-sdk/mcp"

// An Extension is a protocol extension the client opts into, as Python
// FastMCP's ClientExtension is. The client declares it in its capabilities,
// and the extension adds its own methods and middleware to the SDK client.
type Extension interface {
	// Identifier is the extension's name, such as
	// "io.modelcontextprotocol/skills".
	Identifier() string
	// Settings is the object the client declares for the extension, or nil
	// for an empty object. The client does not change it.
	Settings() map[string]any
	// Register runs once per [Connect], before connecting. It can add
	// custom methods with [mcp.AddSendingCustomMethod] and middleware with
	// [mcp.Client.AddSendingMiddleware], such as middleware that sets
	// request _meta.
	Register(*mcp.Client)
}

// BaseExtension implements every method of [Extension] except Identifier,
// with defaults that do nothing: no settings, and a Register that adds
// nothing. Embed it in an extension's type. Later versions may add methods
// to Extension, with defaults on BaseExtension, so a type that embeds it
// keeps compiling.
type BaseExtension struct{}

// Settings returns nil, which declares the extension with no settings.
func (BaseExtension) Settings() map[string]any { return nil }

// Register adds nothing.
func (BaseExtension) Register(*mcp.Client) {}

// WithExtension declares e in the client's capabilities and registers it
// with the SDK client.
func WithExtension(e Extension) Option {
	return func(s *settings) { s.extensions = append(s.extensions, e) }
}
