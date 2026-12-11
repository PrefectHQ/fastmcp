package fastmcp_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// listenAcks returns a channel that receives each acknowledgement the
// server sends for a subscriptions/listen. A notification sent before the
// acknowledgement has no listener to reach, so tests wait for it first.
func listenAcks(s *fastmcp.Server) <-chan struct{} {
	acked := make(chan struct{}, 8)
	s.MCP().AddSendingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			if method == "notifications/subscriptions/acknowledged" {
				acked <- struct{}{}
			}
			return res, err
		}
	})
	return acked
}

// events collects what a listening client receives, as the name of each
// notification.
type events chan string

func (e events) options() *mcp.ClientOptions {
	return &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) { e <- "tools" },
		PromptListChangedHandler: func(context.Context, *mcp.PromptListChangedRequest) {
			e <- "prompts"
		},
		ResourceListChangedHandler: func(context.Context, *mcp.ResourceListChangedRequest) {
			e <- "resources"
		},
	}
}

// listening connects a client that listens for every list change, and
// returns once the server has acknowledged the listen.
func listening(t *testing.T, s *fastmcp.Server) (*mcp.ClientSession, events) {
	t.Helper()
	acked := listenAcks(s)
	got := events(make(chan string, 16))
	cs := connectWith(t, s, got.options())
	<-acked
	return cs, got
}

func TestNotifyMethodsSendListChanged(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		notify func(*fastmcp.Server)
		want   string
	}{
		{"tools", (*fastmcp.Server).NotifyToolsChanged, "tools"},
		{"prompts", (*fastmcp.Server).NotifyPromptsChanged, "prompts"},
		{"resources", (*fastmcp.Server).NotifyResourcesChanged, "resources"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("notify")
			_, got := listening(t, s)

			tt.notify(s)

			if event := <-got; event != tt.want {
				t.Fatalf("got %q", event)
			}
		})
	}
}

func TestNotifyKeepsTheSentinelOutOfTheLists(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("notify")
	cs, got := listening(t, s)
	s.NotifyToolsChanged()
	<-got

	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(tools.Tools) != 0 {
		t.Fatalf("got %v", tools.Tools)
	}
}

func TestRegistrationSendsListChanged(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		register func(*fastmcp.Server)
		want     string
	}{
		{"tool", func(s *fastmcp.Server) { fastmcp.AddTool(s, "t", greet) }, "tools"},
		{"prompt", func(s *fastmcp.Server) { fastmcp.AddPrompt(s, "p", plainPrompt) }, "prompts"},
		{"resource", func(s *fastmcp.Server) { fastmcp.AddResource(s, "test://r", plainResource) }, "resources"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("register")
			_, got := listening(t, s)

			tt.register(s)

			if event := <-got; event != tt.want {
				t.Fatalf("got %q", event)
			}
		})
	}
}

func TestAddingAProviderSendsEveryListChanged(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("provider")
	_, got := listening(t, s)

	s.AddProvider(fixedProvider{name: "p", tools: []string{"t"}, prompts: []string{"p"}, resources: []string{"test://r"}})

	seen := map[string]bool{}
	for len(seen) < 3 {
		seen[<-got] = true
	}
}

func plainPrompt(context.Context, struct{}) (string, error) { return "hello", nil }

func plainResource(context.Context) (string, error) { return "hello", nil }

func plainTemplate(context.Context, struct {
	ID string `json:"id"`
},
) (string, error) {
	return "hello", nil
}

func TestRemovingAComponentStopsServingIt(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		add    func(*fastmcp.Server)
		remove func(*fastmcp.Server) bool
		served func(*mcp.ClientSession) (int, error)
	}{
		{
			"tool",
			func(s *fastmcp.Server) { fastmcp.AddTool(s, "t", greet) },
			func(s *fastmcp.Server) bool { return s.RemoveTool("t") },
			func(cs *mcp.ClientSession) (int, error) {
				r, err := cs.ListTools(context.Background(), nil)
				return len(r.Tools), err
			},
		},
		{
			"prompt",
			func(s *fastmcp.Server) { fastmcp.AddPrompt(s, "p", plainPrompt) },
			func(s *fastmcp.Server) bool { return s.RemovePrompt("p") },
			func(cs *mcp.ClientSession) (int, error) {
				r, err := cs.ListPrompts(context.Background(), nil)
				return len(r.Prompts), err
			},
		},
		{
			"resource",
			func(s *fastmcp.Server) { fastmcp.AddResource(s, "test://r", plainResource) },
			func(s *fastmcp.Server) bool { return s.RemoveResource("test://r") },
			func(cs *mcp.ClientSession) (int, error) {
				r, err := cs.ListResources(context.Background(), nil)
				return len(r.Resources), err
			},
		},
		{
			"resource template",
			func(s *fastmcp.Server) { fastmcp.AddResourceTemplate(s, "test://{id}", plainTemplate) },
			func(s *fastmcp.Server) bool { return s.RemoveResourceTemplate("test://{id}") },
			func(cs *mcp.ClientSession) (int, error) {
				r, err := cs.ListResourceTemplates(context.Background(), nil)
				return len(r.ResourceTemplates), err
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("remove")
			tt.add(s)
			cs := connect(t, s)

			removed := tt.remove(s)
			left, err := tt.served(cs)

			if err != nil || !removed || left != 0 {
				t.Fatalf("removed %v, %d left, error %v", removed, left, err)
			}
		})
	}
}

func TestRemovingAnUnknownComponentReportsFalse(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("remove")

	got := s.RemoveTool("nope") || s.RemovePrompt("nope") || s.RemoveResource("test://nope") ||
		s.RemoveResourceTemplate("test://{nope}")

	if got {
		t.Fatal("reported a removal")
	}
}

func TestARemovedTemplateNoLongerReads(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("remove")
	fastmcp.AddResourceTemplate(s, "test://{id}", plainTemplate)
	cs := connect(t, s)
	s.RemoveResourceTemplate("test://{id}")

	_, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "test://1"})

	if err == nil {
		t.Fatal("read succeeded")
	}
}

func TestRemovingAComponentSendsListChanged(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("remove")
	fastmcp.AddTool(s, "t", greet)
	_, got := listening(t, s)

	s.RemoveTool("t")

	if event := <-got; event != "tools" {
		t.Fatalf("got %q", event)
	}
}

func TestARemovedComponentCanBeRegisteredAgainWithoutAWarning(t *testing.T) {
	t.Parallel()
	var logs strings.Builder
	s := fastmcp.New("remove", fastmcp.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	fastmcp.AddTool(s, "t", greet)
	s.RemoveTool("t")

	fastmcp.AddTool(s, "t", greet)

	if logs.Len() != 0 {
		t.Fatalf("logged %q", logs.String())
	}
}

func TestServerAdvertisesListChangedAndSubscribe(t *testing.T) {
	t.Parallel()

	caps := connect(t, fastmcp.New("caps")).InitializeResult().Capabilities

	if !caps.Tools.ListChanged || !caps.Prompts.ListChanged || !caps.Resources.ListChanged || !caps.Resources.Subscribe {
		t.Fatalf("capabilities %+v", caps)
	}
}

func TestSubscribedClientHearsResourceUpdates(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("subscribe")
	fastmcp.AddResource(s, "test://r", plainResource)
	acked := listenAcks(s)
	updated := make(chan string, 4)
	cs := connectWith(t, s, &mcp.ClientOptions{
		ResourceUpdatedHandler: func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) {
			updated <- req.Params.URI
		},
	})
	if err := cs.Subscribe(t.Context(), &mcp.SubscribeParams{URI: "test://r"}); err != nil {
		t.Fatal(err)
	}
	<-acked

	if err := s.NotifyResourceUpdated(t.Context(), "test://r"); err != nil {
		t.Fatal(err)
	}

	if uri := <-updated; uri != "test://r" {
		t.Fatalf("got %q", uri)
	}
}

func TestNotifyResourceUpdatedWithoutSubscribersIsNotAnError(t *testing.T) {
	t.Parallel()

	err := fastmcp.New("quiet").NotifyResourceUpdated(t.Context(), "test://r")
	if err != nil {
		t.Fatal(err)
	}
}

func TestRemovingASkillFileResourceIsRefused(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("skills")
	s.AddSkill(skills.Must(skills.New("triage", "Route issues.", "Read the issue.", nil)))
	uri := skills.FileURI("triage", "SKILL.md")

	removed := s.RemoveResource(uri)

	got, err := connect(t, s).ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
	if removed || err != nil || len(got.Contents) != 1 {
		t.Fatalf("removed %v, %+v, %v", removed, got, err)
	}
}

func TestRegisteringTheReservedNamePanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("did not panic")
		}
	}()

	fastmcp.AddTool(fastmcp.New("reserved"), "fastmcp.list-changed", greet)
}
