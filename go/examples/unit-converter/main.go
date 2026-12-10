// Command unit-converter is an MCP server with one tool, which converts a
// length from one unit to another.
//
// Run it from the repository root. It serves stdio by default:
//
//	go run ./examples/unit-converter
//
// Set FASTMCP_TRANSPORT=http to serve Streamable HTTP at
// http://127.0.0.1:8000/mcp instead.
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
