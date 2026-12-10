---
title: Quickstart
description: Install fastmcp-go, write a server with one tool, test it, and run it.
---

An MCP server gives a model a set of operations it can call, content it can
read, and prompts it can use. fastmcp-go builds that server from ordinary Go
functions: you write a function that takes a struct and returns a value, and
fastmcp-go derives the schema the client sees, validates the arguments, and
encodes the result. This page builds a server with one tool, tests it, and
runs it.

## Install

fastmcp-go needs Go 1.26 or later. Add it to your module:

```sh
go get github.com/prefectlabs/fastmcp-go
```

The module is pre-release, and its API can change in any release before
v1.0.0. It speaks only MCP protocol version 2026-07-28; [Protocol](protocol.md)
explains what that means for the clients you connect.

### Import paths

The examples in these docs leave out their `import` blocks. These are the
packages they use:

| Package | Import path | What it holds |
| --- | --- | --- |
| `fastmcp` | `github.com/prefectlabs/fastmcp-go` | The server |
| `client` | `github.com/prefectlabs/fastmcp-go/client` | The client |
| `fastmcptest` | `github.com/prefectlabs/fastmcp-go/fastmcptest` | The test kit |
| `skills` | `github.com/prefectlabs/fastmcp-go/skills` | Agent Skills |
| `mcp` | `github.com/modelcontextprotocol/go-sdk/mcp` | The Go SDK's protocol types, such as `mcp.CallToolResult` |
| `jsonschema` | `github.com/google/jsonschema-go/jsonschema` | `jsonschema.Schema`, for a schema you write yourself |

The root package's name is `fastmcp`, and the module path ends in
`fastmcp-go`, so name the import:

```text
fastmcp "github.com/prefectlabs/fastmcp-go"
```

When your code imports `mcp` or `jsonschema`, run `go mod tidy`. It adds
the Go SDK and `jsonschema-go` to your `go.mod` at the versions this module
requires.

## Write a server

This program is the whole server. It is `examples/unit-converter` in the
repository, so you can run it from a checkout with
`go run ./examples/unit-converter`.

```go
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type ConvertArgs struct {
	Value float64 `json:"value" jsonschema:"The length to convert"`
	From  string  `json:"from" jsonschema:"The unit of value" enum:"mm,cm,m,km,in,ft,mi"`
	To    string  `json:"to" jsonschema:"The unit to convert to" enum:"mm,cm,m,km,in,ft,mi"`
}

type Length struct {
	Value float64 `json:"value"`
	Unit  string  `json:"unit"`
}

// metres holds the length of each unit in metres.
var metres = map[string]float64{
	"mm": 0.001, "cm": 0.01, "m": 1, "km": 1000,
	"in": 0.0254, "ft": 0.3048, "mi": 1609.344,
}

// convertLength rounds to nine significant digits, so that 2 ft is 24 in
// and not the 24.000000000000004 that float64 arithmetic gives.
func convertLength(_ context.Context, in ConvertArgs) (Length, error) {
	value := in.Value * metres[in.From] / metres[in.To]
	rounded, err := strconv.ParseFloat(strconv.FormatFloat(value, 'g', 9, 64), 64)
	return Length{Value: rounded, Unit: in.To}, err
}

func newServer() *fastmcp.Server {
	s := fastmcp.New("unit-converter",
		fastmcp.WithInstructions("Convert lengths between metric and imperial units."))
	fastmcp.AddTool(s, "convert_length", convertLength,
		fastmcp.Description("Convert a length from one unit to another."),
		fastmcp.ReadOnly())
	return s
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newServer().Run(ctx)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
```

Four things happen here:

- `ConvertArgs` is the tool's input. Each field becomes a property of the
  input schema: the `json` tag names it, the `jsonschema` tag describes it to
  the model, and the `enum` tag lists the values the client may send. A
  call with any other unit fails validation before `convertLength` runs.
- `Length` is the tool's output. Because it is a struct, the client receives
  an output schema built from it, the value as `structuredContent`, and the
  same value as JSON text for clients that read only text.
- `newServer` builds the server and registers the tool with
  `fastmcp.AddTool`. The name `convert_length` is what the model calls, and
  `fastmcp.Description` is what tells the model when to call it.
  `fastmcp.ReadOnly` marks the tool as one that changes nothing.
- `main` runs the server until Ctrl-C or SIGTERM, the signal a container
  runtime sends to stop a process. Either one ends the context, and `Run`
  waits for calls in progress before it returns. `Run` serves stdio, which
  is how a desktop MCP host starts a local server as a subprocess.

Keeping construction in `newServer` lets the tests build the same server
that `main` runs.

## Test it

`fastmcptest.Connect` connects a real client to the server in memory, with
no subprocess or port, and closes it when the test ends. The test calls the
tool the way a client would and decodes the structured result with
`client.CallToolAs`:

```go
func TestConvertLength(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args ConvertArgs
		want Length
	}{
		{"miles to kilometres", ConvertArgs{Value: 1, From: "mi", To: "km"}, Length{Value: 1.609344, Unit: "km"}},
		{"feet to inches", ConvertArgs{Value: 2, From: "ft", To: "in"}, Length{Value: 24, Unit: "in"}},
		{"same unit", ConvertArgs{Value: 5, From: "m", To: "m"}, Length{Value: 5, Unit: "m"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			conn := fastmcptest.Connect(t, newServer())

			got, err := client.CallToolAs[Length](t.Context(), conn, "convert_length", c.args)
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}
```

Run it with `go test ./...`. [Testing](testing.md) covers the rest of the
test kit, including running one test over memory, stdio, and HTTP.

## Run it

With no configuration, `Run` serves stdio. A host that launches local
servers runs the program and talks to it over standard input and output:

```sh
go build -o unit-converter ./examples/unit-converter
./unit-converter
```

To serve Streamable HTTP instead, set `FASTMCP_TRANSPORT`. The server
listens on `127.0.0.1:8000` and answers at `/mcp`:

```sh
FASTMCP_TRANSPORT=http go run ./examples/unit-converter
```

To call the tool from a terminal, use the `fastmcp` command from Python
FastMCP 4.2.8 or later, which speaks 2026-07-28. With the server above
running, `uvx` runs the command without installing it:

```sh
uvx fastmcp list http://127.0.0.1:8000/mcp
uvx fastmcp call http://127.0.0.1:8000/mcp convert_length value=1 from=mi to=km
```

The call prints the structured result:

```json
{
  "value": 1.609344,
  "unit": "km"
}
```

[Running](running.md) lists every environment variable and option, and shows
how to mount the server in an existing `net/http` mux.

## Next steps

- [Tools](tools.md): schemas, results, errors, and annotations.
- [Resources](resources.md) and [Prompts](prompts.md): the other two kinds
  of component.
- [Context](context.md) and [Elicitation](elicitation.md): logging,
  progress, and asking the user for input during a call.
- [Client](client.md): call any 2026-07-28 server from Go.
- `examples/kitchen-sink` in the repository uses every feature on these
  pages in one server.
