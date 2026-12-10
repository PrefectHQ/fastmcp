# Changelog

All notable changes to fastmcp-rs are recorded here.  The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).  release-plz
writes the entry for each release from the commit history; see
[RELEASING.md](RELEASING.md).

## [0.1.0] - Unreleased

The first release.  fastmcp-rs builds MCP servers and clients on rmcp 3.13
and serves and speaks only MCP 2026-07-28, statelessly;
[docs/protocol.md](docs/protocol.md) describes what older clients and
servers see.  The minimum supported Rust version is 1.88.

### Added

- `FastMCP`, a server with a name, instructions, and a version, shared
  `State<T>` values that handlers take as parameters, error masking with
  `mask_error_details`, list pagination with `list_page_size`, cache hints
  with `cache(ttl, scope)`, and request-state keys with
  `request_state_key`, `request_state_keys` for rotation, and
  `request_state_ttl`.  A server that registers a component needing a
  `State<T>` it was never given fails with `Error::MissingState` before it
  serves a request.
- Tools from functions with `#[tool]` or from closures with `Tool::new`,
  registered with `tools![..]`.  The input schema comes from the parameter
  types through schemars, with descriptions from doc comments, defaults,
  optional parameters, and enums.  Arguments are checked before the
  handler runs, an argument the schema does not name is rejected, and a
  bad argument is reported by name, such as
  `invalid arguments: "a" must be an integer, not a string`.
  `#[tool(blocking)]` runs a function on tokio's blocking thread pool.
- Tool results: a `String` is text, a number or a bool is structured
  content, `Json<T>` sends `T` as structured content with an output schema,
  `Image`, `Audio`, and `File` build content blocks, and `ToolResult` builds
  any result by hand.  Tools have titles, the four annotation hints, meta,
  and tags, sent in `_meta.fastmcp.tags` as Python FastMCP sends them.
- Errors: `ToolError::new` for a message the model always sees, any other
  error through `?` as an unexpected error, which `mask_error_details`
  hides, and `ProtocolError` for a JSON-RPC error, which converts with `?`
  into every component's error type and is never masked.  A panic in any
  handler, including a `#[tool(blocking)]` function, becomes a masked
  error instead of stopping the server.
- Resources and resource templates with `#[resource]` or `Resource::new`,
  with `{name}` and `{name*}` variables bound to typed parameters.  The
  attribute checks the template against the parameters at compile time.
  Templates match in time linear in the URI's length and are at most 8 KiB.
  Each template value is screened after percent-decoding for `..` that
  climbs out, absolute paths, NUL bytes, and `/` in a `{name}` value, as
  Python FastMCP screens them, unless `allow_traversal` exempts the
  variable.  Results can be text, bytes, or JSON.  A handler reports a
  missing resource with `ResourceError::not_found`, and a URI that no
  resource matches gets a not-found error with the URI in its data.
- Prompts with `#[prompt]` or `Prompt::new`, with typed arguments and
  string, message list, or `PromptResult` returns.
- Agent Skills with `Skill::new`, `Skill::from_files`, and
  `Skill::from_directory`, with Python FastMCP's name, description, and
  size limits.  The server serves each file byte for byte at
  `skill://<name>/<path>`, answers `skills/list` sorted by URI and
  `skills/get` under the `io.modelcontextprotocol/skills` extension, and
  sends other `skill://` reads to the server's own resources.
- `Context`, injected into handlers: `debug`, `info`, `warning`, `error`,
  and `log` with a `LogLevel`; `report_progress`; the request ID and
  protocol version; cancellation; request-scoped values with `insert` and
  `get`; `http_headers`; and `client_capabilities`.
- Elicitation from tools with `ctx.elicit`, over the 2026-07-28
  input-required round trip, with a form built from the answer type's
  schema, enum fields included, and `InputRequired` for other input
  requests.
  Earlier answers and the handler's own values from `set_request_state`
  travel in a `requestState` sealed to the server, tool, arguments, and an
  expiry, with a key from `FASTMCP_REQUEST_STATE_KEY` or from code.  Asking
  a client for input it did not declare a capability for fails with the
  JSON-RPC error -32021, which names the missing capability.
- MCP Apps, low level: a tool's `ui` link to a `ui://` resource, the
  `text/html;profile=mcp-app` MIME type as the default for `ui://`
  resources, and the `io.modelcontextprotocol/ui` extension.
- `run()`, which serves stdio or Streamable HTTP as the `FASTMCP_*`
  environment variables choose, `run_stdio`, `run_http`, `serve_http` with
  a listener and a shutdown future, and `http_service()` for mounting in an
  axum or other tower application.  Over HTTP, `run` stops on Ctrl-C or,
  on Unix, SIGTERM, and both `run` and `serve_http` wait for every handler
  to finish before they return.  The server checks `Host` and `Origin`
  against DNS rebinding with Python FastMCP's rules, on a loopback bind and
  wherever an allowlist is configured.
- `client::Client`, which connects in memory, to a program over stdio with
  a tokio or std `Command`, or to a URL with the opt-in `http-client`
  feature.  It lists and calls tools, with `data::<T>()` to decode a result
  and `call_tool_raw` for the raw one, reads resources, gets prompts, and
  lists, gets, and reads skills, checking each file's size and digest.
  `Client::builder()` adds handlers for elicitation, progress, and logs,
  request and connect timeouts, and where a program's standard error goes.
  The client returns `ClientError::UnsupportedProtocol` for a server that
  does not speak 2026-07-28.
- `fastmcp::protocol`, the rmcp protocol types this API uses, and
  `fastmcp::http`, the `http` crate.
- The user guide in `docs/`, with every Rust example compiled and run as a
  doctest, the `fastmcp-server` agent skill with a Rust reference, and the
  `kitchen_sink` and `unit_converter` examples.
