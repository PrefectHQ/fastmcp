package fastmcp_test

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

type Ticket struct {
	Title    string   `json:"title" minlength:"3" maxlength:"80"`
	Contact  string   `json:"contact" format:"email"`
	Priority string   `json:"priority" enum:"low,high" enumtitles:"Low priority,High priority"`
	Areas    []string `json:"areas" enum:"api,ui,docs" minitems:"1"`
	Severity int      `json:"severity,omitempty" minimum:"1" maximum:"5"`
}

func ExampleElicit_fieldTags() {
	s := fastmcp.New("support")
	fastmcp.AddTool(s, "file_ticket", func(ctx context.Context, _ struct{}) (string, error) {
		answer, err := fastmcp.Elicit[Ticket](ctx, "ticket", "Describe the problem")
		if err != nil {
			return "", err
		}
		t := answer.Value
		return fmt.Sprintf("%s (%s) from %s about %v", t.Title, t.Priority, t.Contact, t.Areas), nil
	})

	ctx := context.Background()
	fill := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{
			"title":    "Login fails",
			"contact":  "ada@example.com",
			"priority": "high",
			"areas":    []any{"api", "docs"},
		}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(fill))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "file_ticket", nil))
	_ = c.Close()
	// Output: Login fails (high) from ada@example.com about [api docs] <nil>
}

func ExampleElicitValue() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "drop_table", func(ctx context.Context, _ struct{}) (string, error) {
		answer, err := fastmcp.ElicitValue[bool](ctx, "sure", "Drop the users table?")
		if err != nil {
			return "", err
		}
		if !answer.Accepted() || !answer.Value {
			return "kept the table", nil
		}
		return "dropped the table", nil
	})

	ctx := context.Background()
	yes := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"value": true}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(yes))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "drop_table", nil))
	_ = c.Close()
	// Output: dropped the table <nil>
}

var environments = []fastmcp.Choice{
	{Value: "dev", Title: "Development"},
	{Value: "stg", Title: "Staging"},
	{Value: "prd", Title: "Production"},
}

func ExampleChoice() {
	choice := fastmcp.Choice{Value: "prd", Title: "Production"}

	fmt.Printf("the handler gets %q, the user sees %q\n", choice.Value, choice.Title)
	// Output: the handler gets "prd", the user sees "Production"
}

func ExampleElicitChoice() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "deploy_to", func(ctx context.Context, _ struct{}) (string, error) {
		answer, err := fastmcp.ElicitChoice(ctx, "env", "Where should it go?", environments...)
		if err != nil {
			return "", err
		}
		return "deploying to " + answer.Value, nil
	})

	ctx := context.Background()
	pick := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"value": "stg"}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(pick))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "deploy_to", nil))
	_ = c.Close()
	// Output: deploying to stg <nil>
}

func ExampleElicitChoices() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "deploy_all", func(ctx context.Context, _ struct{}) (string, error) {
		answer, err := fastmcp.ElicitChoices(ctx, "envs", "Where should it go?", environments...)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("deploying to %v", answer.Value), nil
	})

	ctx := context.Background()
	pick := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"value": []any{"dev", "stg"}}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(pick))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "deploy_all", nil))
	_ = c.Close()
	// Output: deploying to [dev stg] <nil>
}

func ExampleElicitURL() {
	s := fastmcp.New("calendar")
	fastmcp.AddTool(s, "connect_calendar", func(ctx context.Context, _ struct{}) (string, error) {
		answer, err := fastmcp.ElicitURL(ctx, "consent", "Connect your calendar to continue.", "https://calendar.example.com/consent")
		if err != nil {
			return "", err
		}
		if !answer.Accepted() {
			return "calendar not connected", nil
		}
		return "waiting for the calendar", nil
	})

	ctx := context.Background()
	open := func(_ context.Context, _ string, params *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		fmt.Println("open:", params.URL)
		return &mcp.ElicitResult{Action: "accept"}, nil
	}
	caps := &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{URL: &mcp.URLElicitationCapabilities{}}}
	c, err := client.Connect(ctx, s.InMemory(), client.WithCapabilities(caps), client.WithElicitationHandler(open))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "connect_calendar", nil))
	_ = c.Close()
	// Output:
	// open: https://calendar.example.com/consent
	// waiting for the calendar <nil>
}

//nolint:staticcheck // SA1019: sampling is deprecated in 2026-07-28 and still supported.
func ExampleInputResponse() {
	s := fastmcp.New("summarizer")
	fastmcp.AddTool(s, "summarize", func(ctx context.Context, _ struct{}) (string, error) {
		answer, ok := fastmcp.InputResponse[*mcp.CreateMessageResult](ctx, "summary")
		if !ok {
			return "", fastmcp.NeedInput(mcp.InputRequestMap{"summary": &mcp.CreateMessageParams{
				Messages:  []*mcp.SamplingMessage{{Role: "user", Content: fastmcp.Text("Summarize the meeting.")}},
				MaxTokens: 100,
			}})
		}
		text, _ := answer.Content.(*mcp.TextContent)
		return "summary: " + text.Text, nil
	})

	ctx := context.Background()
	model := func(context.Context, []*mcp.SamplingMessage, *mcp.CreateMessageParams) (*mcp.CreateMessageResult, error) {
		return &mcp.CreateMessageResult{Model: "stub", Role: "assistant", Content: fastmcp.Text("shipped on Friday")}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithSamplingHandler(model))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "summarize", nil))
	_ = c.Close()
	// Output: summary: shipped on Friday <nil>
}
