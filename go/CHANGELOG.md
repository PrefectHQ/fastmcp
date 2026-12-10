# Changelog

This file records notable changes to this module. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/spec/v2.0.0.html). Each release
tag must have a section here; RELEASING.md describes the steps.

## [Unreleased]

The first release, 0.1.0. It serves and speaks MCP protocol version
2026-07-28 only.

### Added

- A server, `fastmcp.New`, with a name, version, and instructions.
- Tools from typed Go functions with `fastmcp.AddTool`. The input schema
  comes from the argument struct's `json`, `jsonschema`, `default`, and
  `enum` tags, and arguments are validated before the handler runs. A
  struct result gets an output schema and is sent as `structuredContent`.
  `Text`, `Image`, `Audio`, and `File` build content blocks.
- Fixed resources with `fastmcp.AddResource`, and resource templates with
  `{name}` and `{name*}` variables and a path traversal check with
  `fastmcp.AddResourceTemplate`. Templates match in registration order,
  ignore a URI's query and fragment, accept hyphens in variable names, and
  screen fields that decode from JSON, such as a `[]string`, after
  decoding.
- Prompts with typed arguments with `fastmcp.AddPrompt`.
- Argument errors that name the argument and the problem, such as
  `invalid arguments: "count" must be an integer, not a string`, for tool
  arguments that fail validation and for prompt arguments and template
  values that do not decode.
- Agent Skills: the `skills` package, and `Server.AddSkill`, which serves a
  skill's files as `skill://` resources and answers `skills/list` and
  `skills/get` under the `io.modelcontextprotocol/skills` extension, as
  Python FastMCP does, with `resultType` and cache fields on both results.
- Errors: `fastmcp.Error` and `fastmcp.Errorf` for messages the client
  always sees, `WithMaskErrorDetails` to hide the rest with Python
  FastMCP's text, such as `Error calling tool 'name'`, and
  `fastmcp.ErrNotFound` for resources. An error that wraps a
  `*jsonrpc.Error` is masked like any other. A panic in a handler becomes a
  masked error, and the server logs it with its stack, so one bad request
  does not end the process.
- Request context: `Logger`, `Progress`, `RequestID`, `Headers`, and
  `ClientCapabilities`.
- Elicitation by input-required result with `fastmcp.Elicit` and
  `fastmcp.NeedInput`, with round state that `SetState` and `State` carry
  between rounds, sealed with a key from `WithStateKey` or
  `FASTMCP_REQUEST_STATE_KEY`. `WithStateKey` panics on a secret shorter
  than 32 bytes, an empty one included. The server refuses to send an input
  request that needs a client capability the client did not declare, with
  the protocol's missing-capability error (-32021), and refuses
  `NeedInput` with no requests.
- MCP Apps, low level: `fastmcp.UI` and `fastmcp.MIMETypeApp`.
- `Server.Run` over stdio or Streamable HTTP, chosen by option or by the
  `FASTMCP_TRANSPORT`, `FASTMCP_HOST`, `FASTMCP_PORT`, and
  `FASTMCP_STREAMABLE_HTTP_PATH` environment variables, and
  `Server.Handler` for an existing mux. HTTP is stateless and refuses
  cross-origin browser requests except from the origins
  `TrustedOrigins` names; `WithHandlerOptions` passes it to `Run`. `Run`
  does not return while a handler still runs. Over stdio, when the client
  closes its end, `Run` first answers every request it read before then,
  which the Go SDK alone does not.
- The `client` package: `client.Connect` over memory, a command's stdio, or
  Streamable HTTP; every list, read, and get method; `CallToolAs`; the
  skills methods; and handlers for elicitation, logging, and progress. The
  client declares the skills extension, keeps capabilities an option sets,
  and passes a command's standard error through to its own.
- The `fastmcptest` package: `Connect`, `Transports`, and `Recorder`.
- Docs in `docs/`, the `fastmcp-server` agent skill with a Go reference,
  and the `kitchen-sink` and `unit-converter` examples. The examples and
  the quickstart's `main` stop on SIGTERM as well as an interrupt, so `Run`
  shuts down cleanly when a container runtime stops the process.
