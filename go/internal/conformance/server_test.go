package conformance_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/internal/conformance"
)

// The suite's own fixtures, base64-encoded as the suite compares them.
const (
	imageBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg=="
	audioBase64 = "UklGRiYAAABXQVZFZm10IBAAAAABAAEAQB8AAAB9AAACABAAZGF0YQIAAAA="
)

// describe renders content blocks as one line each, so a test compares
// everything the suite checks in one string.
func describe(blocks []mcp.Content) string {
	lines := make([]string, 0, len(blocks))
	for _, b := range blocks {
		switch c := b.(type) {
		case *mcp.TextContent:
			lines = append(lines, "text: "+c.Text)
		case *mcp.ImageContent:
			lines = append(lines, "image "+c.MIMEType+": "+base64.StdEncoding.EncodeToString(c.Data))
		case *mcp.AudioContent:
			lines = append(lines, "audio "+c.MIMEType+": "+base64.StdEncoding.EncodeToString(c.Data))
		case *mcp.EmbeddedResource:
			lines = append(lines, "resource "+c.Resource.URI+" "+c.Resource.MIMEType+": "+c.Resource.Text)
		default:
			lines = append(lines, fmt.Sprintf("unexpected %T", c))
		}
	}
	return strings.Join(lines, "\n")
}

func callTool(t *testing.T, c *client.Client, name string) string {
	t.Helper()
	res, err := c.CallToolRaw(t.Context(), name, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		return "error " + describe(res.Content)
	}
	return describe(res.Content)
}

func TestToolsReturnWhatTheSuiteExpects(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"test_simple_text":            "text: This is a simple text response for testing.",
		"test_image_content":          "image image/png: " + imageBase64,
		"test_audio_content":          "audio audio/wav: " + audioBase64,
		"test_embedded_resource":      "resource test://embedded-resource text/plain: This is an embedded resource",
		"test_multiple_content_types": "text: This is text content\nimage image/png: " + imageBase64 + "\nresource test://embedded-in-multiple text/plain: This is an embedded resource",
		"test_error_handling":         "error text: Error calling tool 'test_error_handling': this tool intentionally returns an error for testing",
		"test_tool_with_logging":      "text: Tool with logging executed successfully",
		"test_tool_with_progress":     "text: Progress reported",
		"test_streaming_elicitation":  "text: Streamed progress notifications",
		"test_logging_tool":           "text: Log attempted; the client receives it only when it asked for a log level.",
		"test_trigger_tool_change":    "text: tools_list_changed published",
		"test_trigger_prompt_change":  "text: prompts_list_changed published",
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := fastmcptest.Connect(t, conformance.New())

			if got := callTool(t, c, name); got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

func TestNotifyingToolsSendNotifications(t *testing.T) {
	t.Parallel()
	cases := map[string]int{
		"test_tool_with_logging":     3,
		"test_tool_with_progress":    3,
		"test_streaming_elicitation": 3,
		"test_logging_tool":          1,
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := fastmcptest.NewRecorder()
			c := fastmcptest.Connect(t, conformance.New(), rec.Options()...)

			callTool(t, c, name)

			// The timeout only bounds a failing run; a passing run returns
			// as soon as the notifications arrive.
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			if err := rec.Wait(ctx, want); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTriggerToolChangeAddsATool(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, conformance.New())
	callTool(t, c, "test_trigger_tool_change")

	if got := callTool(t, c, "__transient_tool_for_list_changed"); got != "text: " {
		t.Fatalf("got %q", got)
	}
}

func TestTriggerPromptChangeAddsAPrompt(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, conformance.New())
	callTool(t, c, "test_trigger_prompt_change")

	res, err := c.GetPrompt(t.Context(), "__transient_prompt_for_list_changed", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := describe([]mcp.Content{res.Messages[0].Content}); got != "text: " {
		t.Fatalf("got %q", got)
	}
}

// answers fills in every form the conformance server asks for, keyed by
// the form's message.
var answers = map[string]map[string]any{
	"What is your name?":                    {"name": "Ada"},
	"Please confirm":                        {"ok": true},
	"Step 1: What is your name?":            {"name": "Ada"},
	"Step 2: What is your favorite color?":  {"color": "blue"},
	"Please provide context for the prompt": {"context": "release notes"},
}

func answering(action string) client.Option {
	return client.WithElicitationHandler(func(_ context.Context, message string, _ *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		// A copy, because the SDK fills defaults into the content in place,
		// and parallel tests answer with the same map.
		return &mcp.ElicitResult{Action: action, Content: maps.Clone(answers[message])}, nil
	})
}

func TestInputRequiredToolsCompleteWithAnswers(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		tool, action, want string
	}{
		"elicitation":    {"test_input_required_result_elicitation", "accept", "text: Hello, Ada!"},
		"request state":  {"test_input_required_result_request_state", "accept", "text: state-ok: requestState received and confirmation accepted"},
		"tampered state": {"test_input_required_result_tampered_state", "accept", "text: state-ok: requestState received and confirmation accepted"},
		"declined":       {"test_input_required_result_request_state", "decline", "text: not confirmed"},
		"multi round":    {"test_input_required_result_multi_round", "accept", "text: Multi-round complete: Ada likes blue"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := fastmcptest.Connect(t, conformance.New(), answering(tc.action))

			if got := callTool(t, c, tc.tool); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// sampling makes a client answer sampling requests, which also makes it
// declare the sampling capability. The scenarios test sampling, which
// 2026-07-28 deprecates.
//
//nolint:staticcheck // SA1019: see above
func sampling() client.Option {
	return client.WithSamplingHandler(func(context.Context, []*mcp.SamplingMessage, *mcp.CreateMessageParams) (*mcp.CreateMessageResult, error) {
		return &mcp.CreateMessageResult{Model: "test", Role: "assistant", Content: &mcp.TextContent{Text: "Hi"}}, nil
	})
}

func TestSamplingAndRootsToolsCompleteWithAnswers(t *testing.T) {
	t.Parallel()
	roots := client.WithRoots(&mcp.Root{URI: "file:///work"}) //nolint:staticcheck // SA1019: see sampling
	cases := map[string]struct {
		tool, want string
		opts       []client.Option
	}{
		"sampling":        {"test_input_required_result_sampling", "text: Sampling response: Hi", []client.Option{sampling()}},
		"roots":           {"test_input_required_result_list_roots", "text: Roots: 1 (file:///work)", []client.Option{roots}},
		"multiple inputs": {"test_input_required_result_multiple_inputs", "text: Received Hi from Ada: Roots: 1 (file:///work); accept", []client.Option{answering("accept"), sampling(), roots}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := fastmcptest.Connect(t, conformance.New(), tc.opts...)

			if got := callTool(t, c, tc.tool); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// A sampling answer that is not text still reaches the tool, which names its
// type.
//
//nolint:staticcheck // SA1019: see sampling
func TestSamplingToolReadsAnAnswerThatIsNotText(t *testing.T) {
	t.Parallel()
	image := client.WithSamplingHandler(func(context.Context, []*mcp.SamplingMessage, *mcp.CreateMessageParams) (*mcp.CreateMessageResult, error) {
		return &mcp.CreateMessageResult{Model: "test", Role: "assistant", Content: &mcp.ImageContent{Data: []byte{1}, MIMEType: "image/png"}}, nil
	})
	c := fastmcptest.Connect(t, conformance.New(), image)

	got := callTool(t, c, "test_input_required_result_sampling")

	if want := "text: Sampling response: *mcp.ImageContent"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestToolsAskOnlyForDeclaredCapabilities(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		tool string
		opts []client.Option
		want string
	}{
		"missing capability, declared": {
			"test_missing_capability",
			[]client.Option{sampling()},
			"text: Client declared the sampling capability; tool executed.",
		},
		"sampling only": {
			"test_input_required_result_capabilities",
			[]client.Option{sampling()},
			"text: Capability-aware input requests fulfilled",
		},
		"elicitation only": {
			"test_input_required_result_capabilities",
			[]client.Option{answering("accept")},
			"text: Capability-aware input requests fulfilled",
		},
		"neither": {
			"test_input_required_result_capabilities", nil,
			"text: No declared client capability supports an in-band input request",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := fastmcptest.Connect(t, conformance.New(), tc.opts...)

			if got := callTool(t, c, tc.tool); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMissingCapabilityIsRefused(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, conformance.New())

	_, err := c.CallToolRaw(t.Context(), "test_missing_capability", map[string]any{})

	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpcErr.Code != mcp.CodeMissingRequiredClientCapabilities || string(rpcErr.Data) != `{"requiredCapabilities":{"sampling":{}}}` {
		t.Fatalf("got %v", err)
	}
}

// describeContents renders resource contents as its MIME type and its text
// or base64 blob.
func describeContents(c *mcp.ResourceContents) string {
	if c.Blob != nil {
		return c.MIMEType + " blob: " + base64.StdEncoding.EncodeToString(c.Blob)
	}
	return c.MIMEType + ": " + c.Text
}

func TestResourcesReadWhatTheSuiteExpects(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"test://static-text":     "text/plain: This is the content of the static text resource.",
		"test://static-binary":   "image/png blob: " + imageBase64,
		"test://template/7/data": `application/json: {"id":"7","templateTest":true,"data":"Data for ID: 7"}`,
	}
	for uri, want := range cases {
		t.Run(uri, func(t *testing.T) {
			t.Parallel()
			c := fastmcptest.Connect(t, conformance.New())

			res, err := c.ReadResource(t.Context(), uri)
			if err != nil {
				t.Fatal(err)
			}
			if got := describeContents(res.Contents[0]); got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

func TestPromptsReturnWhatTheSuiteExpects(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		args map[string]string
		want string
	}{
		"test_simple_prompt":                 {nil, "text: This is a simple prompt for testing."},
		"test_prompt_with_arguments":         {map[string]string{"arg1": "a", "arg2": "b"}, "text: Prompt with arguments: arg1='a', arg2='b'"},
		"test_prompt_with_embedded_resource": {map[string]string{"resourceUri": "test://x"}, "resource test://x text/plain: Embedded resource content for testing.\ntext: Please process the embedded resource above."},
		"test_prompt_with_image":             {nil, "image image/png: " + imageBase64 + "\ntext: Please analyze the image above."},
		"test_input_required_result_prompt":  {nil, "text: Context: release notes"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := fastmcptest.Connect(t, conformance.New(), answering("accept"))

			res, err := c.GetPrompt(t.Context(), name, tc.args)
			if err != nil {
				t.Fatal(err)
			}
			blocks := make([]mcp.Content, 0, len(res.Messages))
			for _, m := range res.Messages {
				blocks = append(blocks, m.Content)
			}
			if got := describe(blocks); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestServerServesSkillsWithSubdirectoryFilesAndFromAProvider(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, conformance.New())

	entries, err := c.ListSkills(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	skill, err := c.ReadSkill(t.Context(), "skill://conformance-demo/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}

	files := slices.Collect(maps.Keys(maps.Collect(skill.Files())))
	slices.Sort(files)
	if len(entries) != 2 || !slices.Equal(files, []string{"SKILL.md", "references/notes.md"}) {
		t.Fatalf("entries %+v, files %v", entries, files)
	}
}

func TestTheCustomHeaderToolDeclaresItsHeader(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, conformance.New())

	tools, err := c.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(tools, func(tool *mcp.Tool) bool { return tool.Name == "test_custom_header" })
	if i < 0 {
		t.Fatal("no test_custom_header tool")
	}
	res, err := c.CallToolRaw(t.Context(), "test_custom_header", map[string]any{"region": "us-west"})
	if err != nil {
		t.Fatal(err)
	}

	schema := fmt.Sprint(tools[i].InputSchema)
	if !strings.Contains(schema, "x-mcp-header:Region") || describe(res.Content) != "text: region: us-west" {
		t.Fatalf("schema %s, result %s", schema, describe(res.Content))
	}
}

func TestPromptArgumentsComplete(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, conformance.New())
	ref := &mcp.CompleteReference{Type: "ref/prompt", Name: "test_prompt_with_arguments"}

	res, err := c.Complete(t.Context(), ref, "arg1", "test", nil)

	if err != nil || strings.Join(res.Completion.Values, ",") != "test-one,test-two" {
		t.Fatalf("got %+v, %v", res, err)
	}
}
