package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/PrefectHQ/fastmcp/go"
	"github.com/PrefectHQ/fastmcp/go/auth"
	"github.com/PrefectHQ/fastmcp/go/events"
	"github.com/PrefectHQ/fastmcp/go/skills"
	"github.com/PrefectHQ/fastmcp/go/tasks"
)

const pixelBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGP4z8BQDwAEgAF/pooBPQAAAABJRU5ErkJggg=="

type none struct{}

type echoArgs struct {
	Text string `json:"text"`
}

type addArgs struct {
	A float64 `json:"a"`
	B float64 `json:"b"`
}

type typedArgs struct {
	Count int      `json:"count"`
	Flag  bool     `json:"flag"`
	Tags  []string `json:"tags"`
	Ratio float64  `json:"ratio" default:"0.5"`
	Note  *string  `json:"note" default:"null"`
}

type filter struct {
	Field string `json:"field"`
	Value string `json:"value"`
}

type searchArgs struct {
	Query   string   `json:"query" jsonschema:"Text to look for."`
	State   string   `json:"state" enum:"open,closed,all" default:"open"`
	Labels  []string `json:"labels" default:"[]"`
	Filters []filter `json:"filters" default:"[]"`
	Limit   int      `json:"limit" minimum:"1" maximum:"100" default:"20"`
}

type buildArgs struct {
	Target string `json:"target"`
}

type cityArgs struct {
	City string `json:"city"`
}

type report struct {
	City       string   `json:"city"`
	Celsius    float64  `json:"celsius"`
	Conditions []string `json:"conditions"`
}

type progressArgs struct {
	Steps int `json:"steps"`
}

type person struct {
	Name string `json:"name"`
}

type userParams struct {
	UserID string `json:"user_id"`
}

type fileParams struct {
	Path string `json:"path"`
}

type reviewArgs struct {
	Code     string `json:"code"`
	Language string `json:"language" default:"python"`
}

type alertFired struct {
	Project string `json:"project"`
}

// newFixture returns the server that every language's agent serves.
func newFixture(withAuth bool, opts ...fastmcp.ServerOption) *fastmcp.Server {
	opts = append(opts,
		fastmcp.WithInstructions("Call echo first."),
		fastmcp.WithExtension(tasks.New(tasks.Tool("build", tasks.Optional))),
		fastmcp.WithExtension(alerts()),
	)
	if withAuth {
		opts = append(opts, fastmcp.WithAuth(&auth.StaticTokenVerifier{
			Tokens: map[string]auth.StaticToken{"good": {ClientID: "conformance"}},
		}))
	}
	s := fastmcp.New("conformance-fixture", opts...)
	addTools(s)
	addContextTools(s)
	addResources(s)
	addPrompts(s)
	s.AddSkill(skills.Must(skills.New("release-notes", "Write release notes.", "List what changed.",
		map[string][]byte{"template.md": []byte("# Release")})))

	kit := fastmcp.New("kit")
	fastmcp.AddTool(kit, "ping", func(context.Context, none) (string, error) {
		return "pong", nil
	}, fastmcp.Description("Answer from the mounted server."))
	fastmcp.AddPrompt(kit, "hello", func(context.Context, none) (string, error) {
		return "Hello from the kit.", nil
	}, fastmcp.Description("Prompt from the mounted server."))
	s.Mount(kit, fastmcp.WithNamespace("kit"))
	return s
}

func addTools(s *fastmcp.Server) {
	fastmcp.AddTool(s, "echo", func(_ context.Context, in echoArgs) (string, error) {
		return in.Text, nil
	}, fastmcp.Description("Return the text unchanged."))
	fastmcp.AddTool(s, "add", func(_ context.Context, in addArgs) (float64, error) {
		return in.A + in.B, nil
	}, fastmcp.Description("Add two numbers."))
	fastmcp.AddTool(s, "fail", func(context.Context, none) (string, error) {
		return "", fastmcp.Errorf("boom")
	}, fastmcp.Description("Fail with a message meant for the caller."))
	fastmcp.AddTool(s, "crash", func(context.Context, none) (string, error) {
		return "", errors.New("kaboom")
	}, fastmcp.Description("Fail with an error nobody planned for."))
	fastmcp.AddTool(s, "typed", func(_ context.Context, in typedArgs) (typedArgs, error) {
		return in, nil
	}, fastmcp.Description("Return the arguments as the tool received them."))
	fastmcp.AddTool(s, "search", func(_ context.Context, in searchArgs) (searchArgs, error) {
		return in, nil
	}, fastmcp.Description("Take the kinds of arguments that published servers take."))
	fastmcp.AddTool(s, "links", func(context.Context, none) ([]mcp.Content, error) {
		return []mcp.Content{
			fastmcp.Text("two files"),
			&mcp.ResourceLink{URI: "fixture://greeting", Name: "greeting"},
			&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{
				URI: "fixture://files/a.txt", MIMEType: "text/plain", Text: "a.txt",
			}},
		}, nil
	}, fastmcp.Description("Return text, a link to a resource, and a resource."))
	fastmcp.AddTool(s, "chart", func(context.Context, none) (string, error) {
		return "chart", nil
	}, fastmcp.Description("Show a chart to a host that renders apps."), fastmcp.UI("ui://fixture/chart.html"))
	fastmcp.AddTool(s, "build", func(_ context.Context, in buildArgs) (string, error) {
		return "built " + in.Target, nil
	}, fastmcp.Description("Run as a background task for a client that supports them."))
	fastmcp.AddTool(s, "report", func(_ context.Context, in cityArgs) (report, error) {
		return report{City: in.City, Celsius: 21.5, Conditions: []string{"clear", "dry"}}, nil
	}, fastmcp.Title("City report"), fastmcp.Description("Return an object with a declared output schema."), fastmcp.ReadOnly())
	fastmcp.AddTool(s, "numbers", func(context.Context, none) ([]int, error) {
		return []int{1, 2, 3}, nil
	}, fastmcp.Description("Return a list."))
	fastmcp.AddTool(s, "nothing", func(context.Context, none) (*fastmcp.ToolResult, error) {
		return nil, nil
	}, fastmcp.Description("Return nothing."))
	fastmcp.AddTool(s, "picture", func(context.Context, none) (*mcp.ImageContent, error) {
		return fastmcp.Image(pixel(), "image/png"), nil
	}, fastmcp.Description("Return an image."))
	fastmcp.AddTool(s, "hidden", func(context.Context, none) (string, error) {
		return "you should not see this", nil
	}, fastmcp.Description("Never listed, because it is disabled."))
	s.Disable(fastmcp.Match{Names: []string{"hidden"}, Components: []string{"tool"}})
}

// addContextTools adds the tools that use the request they run in.
func addContextTools(s *fastmcp.Server) {
	fastmcp.AddTool(s, "progress", func(ctx context.Context, in progressArgs) (string, error) {
		for step := 1; step <= in.Steps; step++ {
			fastmcp.Progress(ctx, float64(step), float64(in.Steps), fmt.Sprintf("step %d", step))
		}
		return "done", nil
	}, fastmcp.Description("Report progress once per step."))
	fastmcp.AddTool(s, "logs", func(ctx context.Context, _ none) (string, error) {
		fastmcp.Logger(ctx).InfoContext(ctx, "one")
		fastmcp.Logger(ctx).WarnContext(ctx, "two")
		return "logged", nil
	}, fastmcp.Description("Send one info and one warning message."))
	fastmcp.AddTool(s, "ask", func(ctx context.Context, _ none) (string, error) {
		answer, err := fastmcp.Elicit[person](ctx, "name", "What is your name?")
		if err != nil {
			return "", err
		}
		if !answer.Accepted() {
			return "No name given.", nil
		}
		return "Hello, " + answer.Value.Name + "!", nil
	}, fastmcp.Description("Ask the client for a name, then greet it."))
	fastmcp.AddTool(s, "slow", func(ctx context.Context, _ none) (string, error) {
		select {
		case <-time.After(2 * time.Second):
			return "too late", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}, fastmcp.Description("Run past its own timeout."), fastmcp.Timeout(50*time.Millisecond))
}

func addResources(s *fastmcp.Server) {
	fastmcp.AddResource(s, "ui://fixture/chart.html", func(context.Context) (string, error) {
		return "<h1>chart</h1>", nil
	})
	fastmcp.AddResource(s, "fixture://greeting", func(context.Context) (string, error) {
		return "hello", nil
	}, fastmcp.Name("greeting"), fastmcp.MIMEType("text/plain"))
	fastmcp.AddResource(s, "fixture://pixel", func(context.Context) ([]byte, error) {
		return pixel(), nil
	}, fastmcp.Name("pixel"), fastmcp.MIMEType("image/png"))
	fastmcp.AddResourceTemplate(s, "fixture://users/{user_id}/profile", func(_ context.Context, p userParams) (map[string]string, error) {
		return map[string]string{"id": p.UserID, "name": "user-" + p.UserID}, nil
	}, fastmcp.Name("profile"), fastmcp.MIMEType("application/json"))
	fastmcp.AddResourceTemplate(s, "fixture://files/{path*}", func(_ context.Context, p fileParams) (string, error) {
		return p.Path, nil
	}, fastmcp.Name("files"), fastmcp.MIMEType("text/plain"))
}

func addPrompts(s *fastmcp.Server) {
	fastmcp.AddPrompt(s, "greet", func(_ context.Context, in person) (string, error) {
		return "Say hello to " + in.Name + ".", nil
	}, fastmcp.Description("Greet someone."))
	fastmcp.AddPrompt(s, "review", func(_ context.Context, in reviewArgs) ([]*mcp.PromptMessage, error) {
		return []*mcp.PromptMessage{
			{Role: "user", Content: fastmcp.Text("Review this " + in.Language + ": " + in.Code)},
			{Role: "assistant", Content: fastmcp.Text("On it.")},
		}, nil
	}, fastmcp.Description("Ask for a code review."), fastmcp.Complete("language", completeLanguage))
}

func completeLanguage(_ context.Context, value string, _ map[string]string) ([]string, error) {
	var matching []string
	for _, name := range []string{"python", "pytorch", "typescript"} {
		if strings.HasPrefix(name, value) {
			matching = append(matching, name)
		}
	}
	return matching, nil
}

// alerts serves a fixed history, where the cursor is a position in it.
func alerts() *events.Extension {
	x := events.New(events.WithPollInterval(time.Second))
	history := []string{"api", "web", "api"}
	fired := events.Define[alertFired](x, "alert.fired", events.Description("An alert fired."))
	fired.SetReader(func(_ context.Context, poll events.Poll) (events.Batch[alertFired], error) {
		start := len(history)
		if poll.Cursor != "" {
			position, err := strconv.Atoi(poll.Cursor)
			if err != nil || position < 0 || position > len(history) {
				return events.Batch[alertFired]{}, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "bad cursor"}
			}
			start = position
		}
		end := len(history)
		if poll.MaxEvents > 0 {
			end = min(end, start+poll.MaxEvents)
		}
		batch := events.Batch[alertFired]{Cursor: strconv.Itoa(end), HasMore: end < len(history)}
		for i := start; i < end; i++ {
			batch.Events = append(batch.Events, events.Event[alertFired]{
				ID:        fmt.Sprintf("alert-%d", i+1),
				Timestamp: time.Date(2026, 1, i+1, 0, 0, 0, 0, time.UTC),
				Data:      alertFired{Project: history[i]},
			})
		}
		return batch, nil
	})
	return x
}

func pixel() []byte {
	data, err := base64.StdEncoding.DecodeString(pixelBase64)
	if err != nil {
		panic(err)
	}
	return data
}
