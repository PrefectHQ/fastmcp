package fastmcp_test

import (
	"context"
	"fmt"
	"log"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// greetingFrom returns a server with two tools named greet, added in
// order, and the text its greet tool returns.
func greetingFrom(b fastmcp.DuplicateBehavior) string {
	s := fastmcp.New("greeter", fastmcp.WithOnDuplicate(b))
	fastmcp.AddTool(s, "greet", func(context.Context, struct{}) (string, error) { return "hello", nil })
	fastmcp.AddTool(s, "greet", func(context.Context, struct{}) (string, error) { return "howdy", nil })

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	text, err := client.CallToolAs[string](ctx, c, "greet", nil)
	if err != nil {
		log.Fatal(err)
	}
	_ = c.Close()
	return text
}

func ExampleWithOnDuplicate() {
	fmt.Println(greetingFrom(fastmcp.DuplicateReplace))
	fmt.Println(greetingFrom(fastmcp.DuplicateIgnore))
	// Output:
	// howdy
	// hello
}

func ExampleDuplicateBehavior() {
	s := fastmcp.New("strict", fastmcp.WithOnDuplicate(fastmcp.DuplicateError))
	fastmcp.AddTool(s, "greet", func(context.Context, struct{}) (string, error) { return "hello", nil })

	defer func() { fmt.Println(recover()) }()
	fastmcp.AddTool(s, "greet", func(context.Context, struct{}) (string, error) { return "howdy", nil })
	// Output: fastmcp: tool "greet" is already registered
}

func ExampleDuplicateWarn() {
	// The default replaces the first greet, and logs a warning.
	fmt.Println(greetingFrom(fastmcp.DuplicateWarn))
	// Output: howdy
}

func ExampleDuplicateError() {
	s := fastmcp.New("strict", fastmcp.WithOnDuplicate(fastmcp.DuplicateError))
	fastmcp.AddPrompt(s, "intro", func(context.Context, struct{}) (string, error) { return "Hi", nil })

	defer func() { fmt.Println(recover()) }()
	fastmcp.AddPrompt(s, "intro", func(context.Context, struct{}) (string, error) { return "Hello", nil })
	// Output: fastmcp: prompt "intro" is already registered
}

func ExampleDuplicateReplace() {
	fmt.Println(greetingFrom(fastmcp.DuplicateReplace))
	// Output: howdy
}

func ExampleDuplicateIgnore() {
	fmt.Println(greetingFrom(fastmcp.DuplicateIgnore))
	// Output: hello
}
