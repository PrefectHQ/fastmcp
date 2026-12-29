// Package openapi serves operations from an OpenAPI 3.0 or 3.1 JSON document
// as MCP tools, resources, and resource templates. [New] builds a server and
// [NewProvider] adds the operations to an existing server. Use [WithBaseURL]
// to choose the API origin or [WithServerURL] to use the document's first
// server. The provider resolves references within the document.
//
// This package has its own module so programs that use the core server can
// choose whether they need an OpenAPI parser.
package openapi
