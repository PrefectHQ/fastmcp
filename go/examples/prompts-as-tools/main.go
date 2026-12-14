// Command prompts-as-tools makes three prompts accessible to tool-only clients.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/transform"
)

type (
	conceptArgs struct {
		Concept string `json:"concept"`
	}
	codeArgs struct {
		Code     string `json:"code"`
		Language string `json:"language,omitempty" default:"go"`
		Focus    string `json:"focus,omitempty" default:"all"`
	}
	reviewArgs struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		Diff        string `json:"diff"`
		Guidelines  string `json:"guidelines,omitempty"`
	}
)

func newServer() *fastmcp.Server {
	s := fastmcp.New("Prompt Tools Demo")
	fastmcp.AddPrompt(s, "explain_concept", func(_ context.Context, in conceptArgs) (string, error) {
		return "Explain " + in.Concept + " in simple terms. Include a definition, common use cases and a simple example.", nil
	})
	fastmcp.AddPrompt(s, "analyze_code", func(_ context.Context, in codeArgs) (string, error) {
		return fmt.Sprintf("Analyze this %s code for bugs, performance, style and security. Focus on %s.\n%s", in.Language, in.Focus, in.Code), nil
	})
	fastmcp.AddPrompt(s, "review_pull_request", func(_ context.Context, in reviewArgs) (string, error) {
		return fmt.Sprintf("Review %s. Summarize the change, raise concerns and recommend whether to approve.\n%s\n%s\n%s", in.Title, in.Description, in.Diff, in.Guidelines), nil
	})
	s.AddTransform(transform.PromptsAsTools())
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
