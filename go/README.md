# FastMCP for Go

[![CI](https://github.com/PrefectHQ/fastmcp/actions/workflows/ci.yml/badge.svg)](https://github.com/PrefectHQ/fastmcp/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/PrefectHQ/fastmcp/go.svg)](https://pkg.go.dev/github.com/PrefectHQ/fastmcp/go)

FastMCP for Go is a framework for building [Model Context Protocol](https://modelcontextprotocol.io)
(MCP) servers and clients in Go. It is the Go port of FastMCP, alongside the
[Python original](https://github.com/PrefectHQ/fastmcp) and the
[TypeScript port](https://github.com/PrefectHQ/fastmcp/tree/main/ts), and it is built
on the official [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk).

> [!WARNING]
> This module is pre-release. Its API can change in any release before
> v1.0.0, and it speaks only MCP protocol version 2026-07-28.

## Install

```sh
go get github.com/PrefectHQ/fastmcp/go
```

The module supports the two most recent Go releases, currently Go 1.26 and
Go 1.27.

## A tool from a function

A tool is a Go function that takes a struct. Its fields and tags become the
schema the client sees:

```go
type ConvertArgs struct {
	Value float64 `json:"value" jsonschema:"The length to convert"`
	From  string  `json:"from" jsonschema:"The unit of value" enum:"mm,cm,m,km,in,ft,mi"`
	To    string  `json:"to" jsonschema:"The unit to convert to" enum:"mm,cm,m,km,in,ft,mi"`
}
```

```go
type Length struct {
	Value float64 `json:"value"`
	Unit  string  `json:"unit"`
}
```

`fastmcp.AddTool` registers the function. fastmcp-go validates each call's
arguments against the schema before the function runs, and sends the struct
it returns as structured content:

```go
func newServer() *fastmcp.Server {
	s := fastmcp.New("unit-converter",
		fastmcp.WithInstructions("Convert lengths between metric and imperial units."))
	fastmcp.AddTool(s, "convert_length", convertLength,
		fastmcp.Description("Convert a length from one unit to another."),
		fastmcp.ReadOnly())
	return s
}
```

`newServer().Run(ctx)` serves it over stdio, or over Streamable HTTP when
`FASTMCP_TRANSPORT=http`. The whole program is
[examples/unit-converter](examples/unit-converter/main.go), and
[examples/kitchen-sink](examples/kitchen-sink/main.go) uses every feature in
one server.

[Browse the runnable examples](examples/README.md) to find a server by topic
or by its Python FastMCP counterpart.

## What is in the module

- `fastmcp`, the root package: the server, with tools, resources, resource
  templates, prompts, skills, logging, progress, and elicitation.
- `client`: a client for any server that speaks MCP 2026-07-28, over
  memory, stdio, or Streamable HTTP.
- `skills`: Agent Skills as values that a server serves and a client reads
  back, compatible with Python FastMCP byte for byte.
- `fastmcptest`: test a server through a real client, in memory or over
  every transport.
- `store`, `store/file`, `store/encrypted`, and the `store/redis` module:
  server-side state in memory, in files, or in Redis, encrypted with
  Fernet, in the formats Python FastMCP uses.

## Documentation

The guide is in [docs/](docs/), starting with the
[quickstart](docs/quickstart.md); [docs/llms.txt](docs/llms.txt) indexes it
for coding agents. The API reference is on
[pkg.go.dev](https://pkg.go.dev/github.com/PrefectHQ/fastmcp/go), with an
example for every exported name. The [fastmcp-server](skills/fastmcp-server/SKILL.md)
skill teaches a coding agent to build MCP servers with FastMCP in Go, Python,
or TypeScript.

## Contributing

[CONTRIBUTING.md](CONTRIBUTING.md) explains how to build, test, and check
your changes. Report vulnerabilities as [SECURITY.md](https://github.com/PrefectHQ/fastmcp/blob/main/SECURITY.md) describes,
not in a public issue.

## License

Apache License 2.0. See [LICENSE](LICENSE).
