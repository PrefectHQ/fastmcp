package fastmcp_test

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

type poemArgs struct {
	Theme string `json:"theme"`
}

func writePoem(_ context.Context, a poemArgs) (string, error) { return "A poem about " + a.Theme, nil }

var themes = []string{"nature", "night", "love", "adventure"}

// themesStartingWith lists the themes that begin with value.
func themesStartingWith(_ context.Context, value string, _ map[string]string) ([]string, error) {
	var out []string
	for _, theme := range themes {
		if strings.HasPrefix(theme, value) {
			out = append(out, theme)
		}
	}
	return out, nil
}

func ExampleComplete() {
	s := fastmcp.New("poems")
	fastmcp.AddPrompt(s, "write_poem", writePoem, fastmcp.Complete("theme", themesStartingWith))

	c, err := client.Connect(context.Background(), s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	ref := &mcp.CompleteReference{Type: "ref/prompt", Name: "write_poem"}
	res, err := c.Complete(context.Background(), ref, "theme", "n", nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Completion.Values)
	_ = c.Close()
	// Output: [nature night]
}

func ExampleCompleteOption() {
	s := fastmcp.New("repos")
	repos := map[string][]string{"prefecthq": {"fastmcp", "prefect"}, "python": {"cpython"}}
	fastmcp.AddResourceTemplate(s, "github://{owner}/{repo}", func(context.Context, struct {
		Owner string `json:"owner"`
		Repo  string `json:"repo"`
	},
	) (string, error) {
		return "README", nil
	}, fastmcp.Complete("repo", func(_ context.Context, _ string, resolved map[string]string) ([]string, error) {
		// The owner the user already chose narrows the repositories.
		return repos[resolved["owner"]], nil
	}))

	c, err := client.Connect(context.Background(), s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	ref := &mcp.CompleteReference{Type: "ref/resource", URI: "github://{owner}/{repo}"}
	res, err := c.Complete(context.Background(), ref, "repo", "", map[string]string{"owner": "prefecthq"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Completion.Values)
	_ = c.Close()
	// Output: [fastmcp prefect]
}

func ExampleCompleteFunc() {
	var complete fastmcp.CompleteFunc = themesStartingWith

	themes, _ := complete(context.Background(), "l", nil)
	fmt.Println(themes)
	// Output: [love]
}

func ExampleWithCompletion() {
	s := fastmcp.New("poems", fastmcp.WithCompletion(func(_ context.Context, req *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
		if req.Ref.Name == "write_poem" && req.Argument == "theme" {
			values, _ := themesStartingWith(context.Background(), req.Value, nil)
			return &fastmcp.Completion{Values: values}, nil
		}
		return nil, nil
	}))
	fastmcp.AddPrompt(s, "write_poem", writePoem)

	c, err := client.Connect(context.Background(), s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	ref := &mcp.CompleteReference{Type: "ref/prompt", Name: "write_poem"}
	res, err := c.Complete(context.Background(), ref, "theme", "a", nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Completion.Values)
	_ = c.Close()
	// Output: [adventure]
}

func ExampleCompletionHandler() {
	var handler fastmcp.CompletionHandler = func(_ context.Context, req *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
		return &fastmcp.Completion{Values: []string{req.Value + "!"}}, nil
	}

	res, _ := handler(context.Background(), &fastmcp.CompletionRequest{Value: "hi"})
	fmt.Println(res.Values)
	// Output: [hi!]
}

func ExampleCompletionRequest() {
	req := fastmcp.CompletionRequest{
		Ref:       &mcp.CompleteReference{Type: "ref/resource", URI: "github://{owner}/{repo}"},
		Argument:  "repo",
		Value:     "fa",
		Arguments: map[string]string{"owner": "prefecthq"},
	}

	fmt.Println(req.Ref.URI, req.Argument, req.Value, req.Arguments["owner"])
	// Output: github://{owner}/{repo} repo fa prefecthq
}

func ExampleCompletion() {
	// A handler that fetched one page of a larger set says so, and the
	// client can show that the list is partial.
	c := fastmcp.Completion{Values: []string{"paris", "prague"}, Total: 40, HasMore: true}

	fmt.Println(len(c.Values), c.Total, c.HasMore)
	// Output: 2 40 true
}
