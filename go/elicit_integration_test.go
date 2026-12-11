package fastmcp_test

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

type askedName struct {
	Name string `json:"name"`
}

// askTwice asks two questions, one per round, and counts its rounds in the
// request state, so its result shows that both answers and the state
// survived the trip through the client.
func askTwice(ctx context.Context) (string, error) {
	rounds, _ := fastmcp.State[int](ctx, "rounds")
	rounds++
	if err := fastmcp.SetState(ctx, "rounds", rounds); err != nil {
		return "", err
	}
	name, err := fastmcp.Elicit[askedName](ctx, "name", "Who is asking?")
	if err != nil {
		return "", err
	}
	confirm, err := fastmcp.Elicit[Confirm](ctx, "confirm", "Greet "+name.Value.Name+"?")
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s %s, yes=%t, rounds=%d", name.Action, name.Value.Name, confirm.Value.Yes, rounds), nil
}

// answerAda accepts askTwice's two questions.
func answerAda() client.Option {
	answers := map[string]map[string]any{
		"Who is asking?": {"name": "Ada"},
		"Greet Ada?":     {"yes": true},
	}
	return client.WithElicitationHandler(func(_ context.Context, message string, _ *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		// A copy, because the SDK fills defaults into the content in place,
		// and parallel calls on one client answer with the same map.
		return &mcp.ElicitResult{Action: "accept", Content: maps.Clone(answers[message])}, nil
	})
}

const adaGreeted = "accept Ada, yes=true, rounds=3"

func TestElicitationRunsEveryRoundOnEveryTransport(t *testing.T) {
	t.Parallel()
	for _, component := range componentCalls {
		t.Run(component.kind, func(t *testing.T) {
			t.Parallel()
			for _, tr := range fastmcptest.Transports() {
				t.Run(tr.Name, func(t *testing.T) {
					t.Parallel()
					c := tr.Connect(t, integrationServer(), answerAda())

					got, err := component.call(t.Context(), c, "greet")

					if err != nil || got != adaGreeted {
						t.Fatalf("got %q, %v; want %q", got, err, adaGreeted)
					}
				})
			}
		})
	}
}

func TestElicitationNeedsTheClientCapability(t *testing.T) {
	t.Parallel()
	for _, component := range componentCalls {
		for _, tr := range fastmcptest.Transports() {
			t.Run(component.kind+"/"+tr.Name, func(t *testing.T) {
				t.Parallel()
				c := tr.Connect(t, integrationServer())

				_, err := component.call(t.Context(), c, "greet")

				if err == nil || !strings.Contains(err.Error(), "the request needs the client's elicitation capability") {
					t.Fatalf("got %v", err)
				}
			})
		}
	}
}
