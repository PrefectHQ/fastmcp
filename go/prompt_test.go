package fastmcp_test

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type reviewArgs struct {
	Topic string   `json:"topic" jsonschema:"What to review"`
	Depth int      `json:"depth,omitempty" jsonschema:"1 to 3"`
	Tags  []string `json:"tags" default:"[\"all\"]"`
}

func review(_ context.Context, a reviewArgs) (string, error) {
	return a.Topic + " " + strconv.Itoa(a.Depth) + " " + strings.Join(a.Tags, ","), nil
}

func getPrompt(t *testing.T, s *fastmcp.Server, name string, args map[string]string) (*mcp.GetPromptResult, error) {
	t.Helper()
	return connect(t, s).GetPrompt(t.Context(), &mcp.GetPromptParams{Name: name, Arguments: args})
}

func promptText(t *testing.T, res *mcp.GetPromptResult, err error) string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	text, _ := res.Messages[0].Content.(*mcp.TextContent)
	return string(res.Messages[0].Role) + ": " + text.Text
}

func TestPromptDecodesTypedArguments(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		args map[string]string
		want string
	}{
		"all given":     {map[string]string{"topic": "notes", "depth": "2", "tags": `["a","b"]`}, "user: notes 2 a,b"},
		"defaults":      {map[string]string{"topic": "notes"}, "user: notes 0 all"},
		"unknown extra": {map[string]string{"topic": "notes", "x": "y"}, "user: notes 0 all"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("p")
			fastmcp.AddPrompt(s, "review", review)

			res, err := getPrompt(t, s, "review", tc.args)

			if got := promptText(t, res, err); got != tc.want {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestPromptArgumentErrorsAreInvalidParams(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		args map[string]string
		want string
	}{
		"missing required": {map[string]string{}, `missing required argument "topic"`},
		"not a number":     {map[string]string{"topic": "x", "depth": "deep"}, `invalid arguments: "depth" must be an integer, not "deep"`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("p")
			fastmcp.AddPrompt(s, "review", review)

			_, err := getPrompt(t, s, "review", tc.args)

			rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
			if !ok || rpcErr.Code != jsonrpc.CodeInvalidParams || !strings.Contains(rpcErr.Message, tc.want) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestPromptIsListedWithItsArguments(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("p")
	fastmcp.AddPrompt(s, "review", review,
		fastmcp.Title("Review"), fastmcp.Description("Start a review."), fastmcp.Tags("notes"))

	res, err := connect(t, s).ListPrompts(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	got := res.Prompts[0]
	want := []mcp.PromptArgument{
		{Name: "topic", Description: "What to review", Required: true},
		{Name: "depth", Description: "1 to 3"},
		{Name: "tags"},
	}
	if got.Name != "review" || got.Title != "Review" || got.Description != "Start a review." ||
		got.Meta["fastmcp"] == nil || len(got.Arguments) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i, arg := range got.Arguments {
		if *arg != want[i] {
			t.Fatalf("argument %d is %+v", i, arg)
		}
	}
}

func TestPromptResultCarriesTheDescription(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("p")
	fastmcp.AddPrompt(s, "review", review, fastmcp.Description("Start a review."))

	res, err := getPrompt(t, s, "review", map[string]string{"topic": "x"})
	if err != nil {
		t.Fatal(err)
	}

	if res.Description != "Start a review." {
		t.Fatalf("got %+v", res)
	}
}

func TestPromptReturnsMessages(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("p")
	fastmcp.AddPrompt(s, "chat", func(context.Context, struct{}) ([]*mcp.PromptMessage, error) {
		return []*mcp.PromptMessage{
			{Role: "assistant", Content: &mcp.TextContent{Text: "hi"}},
			{Role: "user", Content: &mcp.TextContent{Text: "hello"}},
		}, nil
	})

	res, err := getPrompt(t, s, "chat", nil)

	if got := promptText(t, res, err); got != "assistant: hi" || len(res.Messages) != 2 {
		t.Fatalf("got %q", got)
	}
}

func TestPromptResultPassesThrough(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("p")
	fastmcp.AddPrompt(s, "raw", func(context.Context, struct{}) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{
			Description: "raw",
			Messages:    []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: "go"}}},
		}, nil
	})

	res, err := getPrompt(t, s, "raw", nil)

	if got := promptText(t, res, err); got != "user: go" || res.Description != "raw" {
		t.Fatalf("got %q", got)
	}
}

func TestPromptResultWithRequestStateIsRefused(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("p")
	fastmcp.AddPrompt(s, "raw", func(context.Context, struct{}) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{RequestState: "unsealed"}, nil
	})

	_, err := getPrompt(t, s, "raw", nil)

	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpcErr.Code != jsonrpc.CodeInternalError {
		t.Fatalf("got %v", err)
	}
}

func TestPromptErrors(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		opts []fastmcp.ServerOption
		err  error
		want string
	}{
		"plain":                 {nil, errors.New("no notes"), "no notes"},
		"plain, masked":         {[]fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()}, errors.New("no notes"), "Error rendering prompt 'fail'"},
		"fastmcp error, masked": {[]fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()}, fastmcp.Errorf("no notes"), "no notes"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("p", append(tc.opts, fastmcp.WithLogger(slog.New(slog.DiscardHandler)))...)
			fastmcp.AddPrompt(s, "fail", func(context.Context, struct{}) (string, error) { return "", tc.err })

			_, err := getPrompt(t, s, "fail", nil)

			rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
			if !ok || rpcErr.Message != tc.want {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestBadPromptPanics(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		add  func(*fastmcp.Server)
		want string
	}{
		"arguments not a struct": {func(s *fastmcp.Server) {
			fastmcp.AddPrompt(s, "p", func(context.Context, string) (string, error) { return "", nil })
		}, "is not a struct"},
		"result type": {func(s *fastmcp.Server) {
			fastmcp.AddPrompt(s, "p", func(context.Context, struct{}) (int, error) { return 0, nil })
		}, `prompt "p" returns int`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := panicText(func() { tc.add(fastmcp.New("p")) })

			if !strings.Contains(got, tc.want) {
				t.Fatalf("panic %q does not contain %q", got, tc.want)
			}
		})
	}
}
