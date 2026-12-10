package fastmcp

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// askedAnswer asks the client for input "a" in the first round and
// returns the answer in the second.
func askedAnswer(ctx context.Context) (string, error) {
	r, _ := requestFrom(ctx)
	a, ok := r.answer("a")
	if !ok {
		return "", NeedInput(ask("a"))
	}
	return fmt.Sprint(a.Content["v"]), nil
}

type roundParams struct {
	ID string `json:"id"`
}

func TestResourceAsksForInput(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		add func(*Server)
		uri string
	}{
		"fixed": {func(s *Server) { AddResource(s, "ask://fixed", askedAnswer) }, "ask://fixed"},
		"template": {func(s *Server) {
			AddResourceTemplate(s, "ask://{id}", func(ctx context.Context, _ roundParams) (string, error) {
				return askedAnswer(ctx)
			})
		}, "ask://7"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := New("rounds")
			tc.add(s)
			cs := connectInternal(t, s, &mcp.ClientOptions{ElicitationHandler: echoAnswers})

			res, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: tc.uri})
			if err != nil {
				t.Fatal(err)
			}

			if got := res.Contents[0].Text; got != "a" {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestResourceRetryWithForgedStateIsInvalidParams(t *testing.T) {
	t.Parallel()
	s := New("rounds")
	AddResource(s, "ask://fixed", askedAnswer)
	cs := connectInternal(t, s, nil)

	_, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "ask://fixed", RequestState: "forged"})

	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpcErr.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("got %v", err)
	}
}

func TestPromptAsksForInput(t *testing.T) {
	t.Parallel()
	s := New("rounds")
	AddPrompt(s, "ask", func(ctx context.Context, _ struct{}) (string, error) { return askedAnswer(ctx) })
	cs := connectInternal(t, s, &mcp.ClientOptions{ElicitationHandler: echoAnswers})

	res, err := cs.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: "ask"})
	if err != nil {
		t.Fatal(err)
	}

	if text, _ := res.Messages[0].Content.(*mcp.TextContent); text.Text != "a" {
		t.Fatalf("got %+v", res.Messages[0])
	}
}

func TestPromptRetryWithForgedStateIsInvalidParams(t *testing.T) {
	t.Parallel()
	s := New("rounds")
	AddPrompt(s, "ask", func(ctx context.Context, _ struct{}) (string, error) { return askedAnswer(ctx) })
	cs := connectInternal(t, s, nil)

	_, err := cs.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: "ask", RequestState: "forged"})

	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpcErr.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("got %v", err)
	}
}
