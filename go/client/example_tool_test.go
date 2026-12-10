package client_test

import (
	"context"
	"errors"
	"fmt"
	"log"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

type DivideArgs struct {
	A float64 `json:"a"`
	B float64 `json:"b"`
}

type Quotient struct {
	Value float64 `json:"value"`
}

// newCalculator returns a server with one tool, divide, that fails when
// asked to divide by zero.
func newCalculator() *fastmcp.Server {
	s := fastmcp.New("calculator")
	fastmcp.AddTool(s, "divide", func(_ context.Context, in DivideArgs) (Quotient, error) {
		if in.B == 0 {
			return Quotient{}, fastmcp.Errorf("cannot divide %g by zero", in.A)
		}
		return Quotient{Value: in.A / in.B}, nil
	})
	return s
}

func ExampleCallToolAs() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newCalculator().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	q, err := client.CallToolAs[Quotient](ctx, c, "divide", DivideArgs{A: 7, B: 2})
	fmt.Println(q.Value, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: 3.5 <nil>
}

func ExampleClient_CallTool() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newCalculator().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	res, err := c.CallTool(ctx, "divide", map[string]any{"a": 7, "b": 2})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.StructuredContent)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: map[value:3.5]
}

func ExampleClient_CallToolRaw() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newCalculator().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	res, err := c.CallToolRaw(ctx, "divide", DivideArgs{A: 7, B: 0})
	fmt.Println(res.IsError, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: true <nil>
}

func ExampleToolCallError() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newCalculator().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	_, err = c.CallTool(ctx, "divide", DivideArgs{A: 7, B: 0})
	var toolErr *client.ToolCallError
	if errors.As(err, &toolErr) {
		fmt.Println(toolErr.Tool, "failed:", toolErr.Message)
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: divide failed: cannot divide 7 by zero
}

func ExampleToolCallError_Error() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newCalculator().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	_, err = client.CallToolAs[Quotient](ctx, c, "divide", DivideArgs{A: 1, B: 0})
	fmt.Println(err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: cannot divide 1 by zero
}
