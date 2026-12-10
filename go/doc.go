// Package fastmcp builds Model Context Protocol (MCP) servers from ordinary
// Go functions.
//
// Create a [Server] with [New], then register components on it. [AddTool]
// turns a function that takes a struct into a tool: the struct's fields and
// tags become the input schema, the arguments are validated before the
// function runs, and the result is encoded for the client. [AddResource],
// [AddResourceTemplate], and [AddPrompt] do the same for resources,
// resource templates, and prompts, and [Server.AddSkill] serves an Agent
// Skill. Handlers reach the request through their context: [Logger],
// [Progress], and [Elicit], which asks the user for input.
//
// [Server.Run] serves stdio, or Streamable HTTP when FASTMCP_TRANSPORT is
// "http". [Server.Handler] returns an [net/http.Handler] to mount in an
// existing mux, and [Server.InMemory] connects a client in the same process.
//
// The server speaks only MCP protocol version 2026-07-28, statelessly. Three
// subpackages complete the module: client connects to any 2026-07-28
// server, skills holds Agent Skills as values, and fastmcptest tests a
// server through a real client.
//
// The user guide is in the docs directory of the module, starting at
// docs/quickstart.md. fastmcp-go is the Go port of FastMCP, which also
// exists for Python (https://github.com/PrefectHQ/fastmcp) and TypeScript
// (https://github.com/PrefectHQ/fastmcp-ts). It is pre-release: the API can
// change in any release before v1.0.0.
package fastmcp
