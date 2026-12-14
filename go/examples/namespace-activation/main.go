// Command namespace-activation toggles groups of simulated tools for a stdio caller.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

const (
	finance = "namespace:finance"
	admin   = "namespace:admin"
)

type (
	portfolioArgs struct {
		Symbols []string `json:"symbols"`
	}
	quoteArgs struct {
		Symbol string `json:"symbol"`
	}
	tradeArgs struct {
		Symbol   string `json:"symbol"`
		Quantity int    `json:"quantity"`
		Side     string `json:"side"`
	}
	userArgs struct {
		Username string `json:"username"`
	}
)

func activate(tag string) func(context.Context, struct{}) (string, error) {
	return func(ctx context.Context, _ struct{}) (string, error) {
		return tag + " activated", fastmcp.EnableComponents(ctx, fastmcp.Match{Tags: []string{tag}})
	}
}

func newServer() *fastmcp.Server {
	s := fastmcp.New("Multi-Domain Assistant")
	fastmcp.AddTool(s, "analyze_portfolio", func(_ context.Context, in portfolioArgs) (string, error) {
		return "Portfolio analysis for: " + strings.Join(in.Symbols, ", "), nil
	}, fastmcp.Tags(finance))
	fastmcp.AddTool(s, "get_market_data", func(_ context.Context, in quoteArgs) (map[string]any, error) {
		return map[string]any{"symbol": in.Symbol, "price": 150.25, "change": "+2.5%"}, nil
	}, fastmcp.Tags(finance))
	fastmcp.AddTool(s, "execute_trade", func(_ context.Context, in tradeArgs) (string, error) {
		return fmt.Sprintf("Simulated %s order: %d shares of %s", in.Side, in.Quantity, in.Symbol), nil
	}, fastmcp.Tags(finance))
	fastmcp.AddTool(s, "list_users", func(context.Context, struct{}) ([]string, error) { return []string{"alice", "bob", "charlie"}, nil }, fastmcp.Tags(admin))
	fastmcp.AddTool(s, "reset_user_password", func(_ context.Context, in userArgs) (string, error) {
		return "Simulated password reset for " + in.Username, nil
	}, fastmcp.Tags(admin))

	// Visibility controls discovery. Anyone can activate these simulated tools.
	s.Disable(fastmcp.Match{Tags: []string{finance, admin}})
	fastmcp.AddTool(s, "activate_finance", activate(finance))
	fastmcp.AddTool(s, "activate_admin", activate(admin))
	fastmcp.AddTool(s, "deactivate_all", func(ctx context.Context, _ struct{}) (string, error) {
		return "All namespaces deactivated", fastmcp.ResetVisibility(ctx)
	})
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
