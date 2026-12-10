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
  `fastmcp.AddResourceTemplate`.
- Prompts with typed arguments with `fastmcp.AddPrompt`.
- Agent Skills: the `skills` package, and `Server.AddSkill`, which serves a
  skill's files as `skill://` resources and answers `skills/list` and
  `skills/get` under the `io.modelcontextprotocol/skills` extension, as
  Python FastMCP does.
- Errors: `fastmcp.Error` and `fastmcp.Errorf` for messages the client
  always sees, `WithMaskErrorDetails` to hide the rest, and
  `fastmcp.ErrNotFound` for resources.
- Request context: `Logger`, `Progress`, `RequestID`, and `Headers`.
- Elicitation by input-required result with `fastmcp.Elicit` and
  `fastmcp.NeedInput`, with round state that `SetState` and `State` carry
  between rounds, sealed with a key from `WithStateKey` or
  `FASTMCP_REQUEST_STATE_KEY`.
- MCP Apps, low level: `fastmcp.UI` and `fastmcp.MIMETypeApp`.
- `Server.Run` over stdio or Streamable HTTP, chosen by option or by the
  `FASTMCP_TRANSPORT`, `FASTMCP_HOST`, `FASTMCP_PORT`, and
  `FASTMCP_STREAMABLE_HTTP_PATH` environment variables, and
  `Server.Handler` for an existing mux. HTTP is stateless and refuses
  cross-origin browser requests.
- The `client` package: `client.Connect` over memory, a command's stdio, or
  Streamable HTTP; every list, read, and get method; `CallToolAs`; the
  skills methods; and handlers for elicitation, logging, and progress.
- The `fastmcptest` package: `Connect`, `Transports`, and `Recorder`.
- Docs in `docs/`, the `fastmcp-server` agent skill with a Go reference,
  and the `kitchen-sink` and `unit-converter` examples.
