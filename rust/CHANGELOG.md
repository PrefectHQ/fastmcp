# Changelog

All notable changes to fastmcp-rs are recorded here.  The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).  release-plz
writes the entry for each release from the commit history; see
[RELEASING.md](RELEASING.md).

## [0.1.0] - Unreleased

The first release.  fastmcp-rs builds MCP servers and clients on rmcp 3.13
and speaks only MCP 2026-07-28; [docs/protocol.md](docs/protocol.md)
describes what older clients and servers see.

### Added

- `FastMCP`, a server with a name, instructions, a version, shared
  `State<T>` values, error masking, list pagination, cache hints, and keys
  for sealed request state.
- Tools from functions with `#[tool]` or from closures with `Tool::new`,
  registered with `tools![..]`.  Input schemas come from schemars, with
  parameter descriptions from doc comments, and arguments are checked before
  the handler runs.  Results can be text, `Json<T>` structured content,
  images, audio, files, or a `ToolResult`; `ToolError` reports a failure to
  the model.  Tools have titles, annotations, tags, and meta, and a panicking
  handler returns an error instead of stopping the server.
- Resources and resource templates with `#[resource]` or `Resource::new`,
  with `{name}` and `{name*}` variables and a screen that rejects path
  traversal unless a template allows it.
- Prompts with `#[prompt]` or `Prompt::new`.
- Agent Skills with `Skill::new`, `Skill::from_files`, and
  `Skill::from_directory`, served under `skill://` URIs that match Python
  FastMCP's.
- `Context`, injected into handlers, for logging to the client, progress,
  the request ID, cancellation, and request-scoped values.
- Elicitation from tools with `ctx.elicit`, over the 2026-07-28
  input-required round trip, with request state sealed by a key from
  `FASTMCP_REQUEST_STATE_KEY` or from code.
- MCP Apps: a tool's `ui` link to a `ui://` resource, and the
  `io.modelcontextprotocol/ui` extension.
- `run()`, which serves stdio or Streamable HTTP as the `FASTMCP_*`
  environment variables choose, `run_stdio`, `run_http`, `serve_http`, and
  `http_service()` for mounting in an axum or other tower application, with
  Host and Origin checks.
- `client::Client`, which connects in memory, to a subprocess over stdio,
  or to a URL with the opt-in `http-client` feature, and lists and calls
  tools, resources, prompts, and skills, with handlers for elicitation,
  progress, and logs.
- The user guide in `docs/`, with every example compiled and run as a
  doctest, the `fastmcp-server` agent skill, and the `kitchen_sink` and
  `unit_converter` examples.
