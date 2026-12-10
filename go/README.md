# FastMCP for Go

[![CI](https://github.com/prefectlabs/fastmcp-go/actions/workflows/ci.yml/badge.svg)](https://github.com/prefectlabs/fastmcp-go/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/prefectlabs/fastmcp-go.svg)](https://pkg.go.dev/github.com/prefectlabs/fastmcp-go)

FastMCP for Go is a framework for building [Model Context Protocol](https://modelcontextprotocol.io)
(MCP) servers and clients in Go. It is the Go port of FastMCP, alongside the
[Python original](https://github.com/PrefectHQ/fastmcp) and the
[TypeScript port](https://github.com/PrefectHQ/fastmcp-ts).

> [!WARNING]
> This module is pre-release. It has no server or client yet, and its API
> will change without notice until v1.0.0.

## Install

```sh
go get github.com/prefectlabs/fastmcp-go
```

The module supports the two most recent Go releases, currently Go 1.26 and
Go 1.27.

## Contributing

[CONTRIBUTING.md](CONTRIBUTING.md) explains how to build, test, and check
your changes. Report vulnerabilities as [SECURITY.md](SECURITY.md) describes,
not in a public issue.

## License

Apache License 2.0. See [LICENSE](LICENSE).
