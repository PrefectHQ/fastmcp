// Command versioning offers versioned tools, resources and prompts with an optional -before version ceiling.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

var before = flag.String("before", "", "Expose versions below this version")

type (
	pair struct {
		X int `json:"x"`
		Y int `json:"y"`
	}
	triple struct {
		X int `json:"x"`
		Y int `json:"y"`
		Z int `json:"z,omitempty"`
	}
	summary struct {
		Text string `json:"text"`
	}
	styled struct {
		Text  string `json:"text"`
		Style string `json:"style,omitempty" default:"concise"`
	}
)

type (
	charge struct {
		Amount   int    `json:"amount"`
		Currency string `json:"currency,omitempty" default:"USD"`
	}
	keyedCharge struct {
		Amount   int    `json:"amount"`
		Currency string `json:"currency,omitempty" default:"USD"`
		Key      string `json:"idempotency_key,omitempty"`
	}
	annotatedCharge struct {
		Amount   int            `json:"amount"`
		Currency string         `json:"currency,omitempty" default:"USD"`
		Key      string         `json:"idempotency_key,omitempty"`
		Metadata map[string]any `json:"metadata,omitempty"`
	}
)

// All three handlers simulate a charge without contacting a payment service.
func addCharges(s *fastmcp.Server) {
	fastmcp.AddTool(s, "charge", func(_ context.Context, in charge) (map[string]any, error) {
		return map[string]any{"status": "charged", "amount": in.Amount, "currency": in.Currency}, nil
	}, fastmcp.Versioned("1.0"))
	fastmcp.AddTool(s, "charge", func(_ context.Context, in keyedCharge) (map[string]any, error) {
		return map[string]any{"status": "charged", "amount": in.Amount, "idempotency_key": in.Key}, nil
	}, fastmcp.Versioned("1.1"))
	fastmcp.AddTool(s, "charge", func(_ context.Context, in annotatedCharge) (map[string]any, error) {
		return map[string]any{"status": "charged", "amount": in.Amount, "metadata": in.Metadata}, nil
	}, fastmcp.Versioned("2.0"))
}

func newServer() *fastmcp.Server {
	return versioned(*before)
}

func versioned(ceiling string) *fastmcp.Server {
	s := fastmcp.New("Versioned API")
	fastmcp.AddTool(s, "calculate", func(_ context.Context, in pair) (int, error) { return in.X + in.Y, nil }, fastmcp.Versioned("1.0"))
	fastmcp.AddTool(s, "calculate", func(_ context.Context, in triple) (int, error) { return in.X + in.Y + in.Z, nil }, fastmcp.Versioned("2.0"))
	fastmcp.AddResource(s, "config://app", func(context.Context) (map[string]any, error) { return map[string]any{"format": "legacy"}, nil }, fastmcp.Versioned("1.0"))
	fastmcp.AddResource(s, "config://app", func(context.Context) (map[string]any, error) {
		return map[string]any{"format": "modern", "telemetry": true}, nil
	}, fastmcp.Versioned("2.0"))
	fastmcp.AddPrompt(s, "summarize", func(_ context.Context, in summary) (string, error) { return "Summarize: " + in.Text, nil }, fastmcp.Versioned("1.0"))
	fastmcp.AddPrompt(s, "summarize", func(_ context.Context, in styled) (string, error) {
		return "Summarize in a " + in.Style + " style: " + in.Text, nil
	}, fastmcp.Versioned("2.0"))
	addCharges(s)
	if ceiling != "" {
		s.AddVersionFilter(fastmcp.VersionFilter{LT: ceiling})
	}
	return s
}

func main() {
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newServer().Run(ctx)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
