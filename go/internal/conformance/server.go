// Package conformance builds the server that the MCP conformance suite
// (@modelcontextprotocol/conformance) tests. The suite calls tools,
// resources, and prompts by name, so the names and texts here follow
// go-sdk's conformance/everything-server, which follows the suite's own
// TypeScript example server.
//
// Everything is registered through the fastmcp public API. A scenario that
// fastmcp-go has no API for is listed in conformance/expected-failures.yml
// with its reason, and has no handler here.
package conformance

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// The suite's own fixtures, as go-sdk's everything-server sends them: a 1x1
// red PNG and a WAV file of silence.
var (
	//go:embed testdata/image.png
	imagePNG []byte
	//go:embed testdata/audio.wav
	audioWAV []byte
)

// New returns the conformance server.
func New(opts ...fastmcp.ServerOption) *fastmcp.Server {
	opts = append([]fastmcp.ServerOption{
		fastmcp.WithCache(time.Minute, "public"), tasksExtension(),
	}, opts...)
	s := fastmcp.New("mcp-conformance-test-server", opts...)
	addContentTools(s)
	addNotifyingTools(s)
	addListChangeTools(s)
	addInputTools(s)
	addSamplingAndRootsTools(s)
	addCapabilityTools(s)
	addResources(s)
	addPrompts(s)
	addSkills(s)
	addTaskTools(s)
	return s
}

type none struct{}

// regionArgs carries its argument in an Mcp-Param-Region header too, so
// the suite's http-custom-header-server-validation scenario has a tool to
// test.
type regionArgs struct {
	Region string `json:"region" mcpheader:"Region"`
}

func addContentTools(s *fastmcp.Server) {
	fastmcp.AddTool(s, "test_simple_text",
		func(context.Context, none) (string, error) {
			return "This is a simple text response for testing.", nil
		},
		fastmcp.Description("Tests simple text content response"))
	fastmcp.AddTool(s, "test_custom_header",
		func(_ context.Context, in regionArgs) (string, error) {
			return "region: " + in.Region, nil
		},
		fastmcp.Description("Tests that the server checks an Mcp-Param-Region header against the argument it carries"))
	fastmcp.AddTool(s, "test_image_content",
		func(context.Context, none) (*mcp.ImageContent, error) {
			return fastmcp.Image(imagePNG, "image/png"), nil
		},
		fastmcp.Description("Tests image content response"))
	fastmcp.AddTool(s, "test_audio_content",
		func(context.Context, none) (*mcp.AudioContent, error) {
			return fastmcp.Audio(audioWAV, "audio/wav"), nil
		},
		fastmcp.Description("Tests audio content response"))
	fastmcp.AddTool(s, "test_embedded_resource",
		func(context.Context, none) (*mcp.EmbeddedResource, error) {
			return embeddedText("test://embedded-resource"), nil
		},
		fastmcp.Description("Tests embedded resource content response"))
	fastmcp.AddTool(s, "test_multiple_content_types",
		func(context.Context, none) ([]mcp.Content, error) {
			return []mcp.Content{
				fastmcp.Text("This is text content"),
				fastmcp.Image(imagePNG, "image/png"),
				embeddedText("test://embedded-in-multiple"),
			}, nil
		},
		fastmcp.Description("Tests response with multiple content types (text, image, resource)"))
	fastmcp.AddTool(s, "test_error_handling",
		func(context.Context, none) (string, error) {
			return "", errors.New("this tool intentionally returns an error for testing")
		},
		fastmcp.Description("Tests error response handling"))
}

// embeddedText returns a text resource block at uri. fastmcp.File puts its
// block under file:///, and the suite checks for these test:// URIs.
func embeddedText(uri string) *mcp.EmbeddedResource {
	return &mcp.EmbeddedResource{Resource: &mcp.ResourceContents{
		URI:      uri,
		MIMEType: "text/plain",
		Text:     "This is an embedded resource",
	}}
}

func addNotifyingTools(s *fastmcp.Server) {
	fastmcp.AddTool(s, "test_tool_with_logging",
		func(ctx context.Context, _ none) (string, error) {
			log := fastmcp.Logger(ctx)
			log.Info("Tool execution started")
			log.Info("Tool processing data")
			log.Info("Tool execution completed")
			return "Tool with logging executed successfully", nil
		},
		fastmcp.Description("Tests tool that emits log messages during execution"))
	fastmcp.AddTool(s, "test_tool_with_progress",
		func(ctx context.Context, _ none) (string, error) {
			sendProgress(ctx)
			return "Progress reported", nil
		},
		fastmcp.Description("Tests tool that reports progress notifications"))
	fastmcp.AddTool(s, "test_streaming_elicitation",
		func(ctx context.Context, _ none) (string, error) {
			sendProgress(ctx)
			return "Streamed progress notifications", nil
		},
		fastmcp.Description("Streams progress notifications while a call is in flight"))
	fastmcp.AddTool(s, "test_logging_tool",
		func(ctx context.Context, _ none) (string, error) {
			fastmcp.Logger(ctx).Info("test_logging_tool executed")
			return "Log attempted; the client receives it only when it asked for a log level.", nil
		},
		fastmcp.Description("Emits a log message, which the client receives only when it set a log level"))
}

func sendProgress(ctx context.Context) {
	for _, step := range []float64{0, 50, 100} {
		fastmcp.Progress(ctx, step, 100, fmt.Sprintf("Completed step %.0f of 100", step))
	}
}

// addListChangeTools adds tools that register a component while the server
// is serving, which makes the SDK send a list_changed notification.
func addListChangeTools(s *fastmcp.Server) {
	fastmcp.AddTool(s, "test_trigger_tool_change",
		func(context.Context, none) (string, error) {
			fastmcp.AddTool(s, "__transient_tool_for_list_changed",
				func(context.Context, none) (string, error) { return "", nil },
				fastmcp.Description("Transient tool used to trigger tools/list_changed"))
			return "tools_list_changed published", nil
		},
		fastmcp.Description("Adds a tool, which sends notifications/tools/list_changed"))
	fastmcp.AddTool(s, "test_trigger_prompt_change",
		func(context.Context, none) (string, error) {
			fastmcp.AddPrompt(s, "__transient_prompt_for_list_changed",
				func(context.Context, none) (string, error) { return "", nil },
				fastmcp.Description("Transient prompt used to trigger prompts/list_changed"))
			return "prompts_list_changed published", nil
		},
		fastmcp.Description("Adds a prompt, which sends notifications/prompts/list_changed"))
}

type nameForm struct {
	Name string `json:"name"`
}

type colorForm struct {
	Color string `json:"color"`
}

type confirmForm struct {
	OK bool `json:"ok"`
}

type contextForm struct {
	Context string `json:"context"`
}

// addInputTools adds the tools of the input-required (SEP-2322) scenarios.
// Each asks with fastmcp.Elicit, so the request state the client carries
// between rounds is the sealed state fastmcp builds.
func addInputTools(s *fastmcp.Server) {
	fastmcp.AddTool(s, "test_input_required_result_elicitation",
		func(ctx context.Context, _ none) (string, error) {
			answer, err := fastmcp.Elicit[nameForm](ctx, "user_name", "What is your name?")
			if err != nil {
				return "", err
			}
			return "Hello, " + answer.Value.Name + "!", nil
		},
		fastmcp.Description("Asks for the caller's name with an input-required result"))
	fastmcp.AddTool(s, "test_input_required_result_request_state",
		confirm, fastmcp.Description("Asks for confirmation and carries request state between rounds"))
	fastmcp.AddTool(s, "test_input_required_result_tampered_state",
		confirm, fastmcp.Description("Refuses a retry whose request state was changed"))
	fastmcp.AddTool(s, "test_input_required_result_multi_round",
		func(ctx context.Context, _ none) (string, error) {
			name, err := fastmcp.Elicit[nameForm](ctx, "step1", "Step 1: What is your name?")
			if err != nil {
				return "", err
			}
			color, err := fastmcp.Elicit[colorForm](ctx, "step2", "Step 2: What is your favorite color?")
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Multi-round complete: %s likes %s", name.Value.Name, color.Value.Color), nil
		},
		fastmcp.Description("Asks two questions in two rounds before it completes"))
}

// addSamplingAndRootsTools adds the tools that ask for sampling, for the
// client's roots, and for all three kinds of input at once, and read the
// answers with fastmcp.InputResponse. The scenarios test sampling and
// roots, which 2026-07-28 deprecates.
//
//nolint:staticcheck // SA1019: see above
func addSamplingAndRootsTools(s *fastmcp.Server) {
	fastmcp.AddTool(s, "test_input_required_result_sampling",
		func(ctx context.Context, _ none) (string, error) {
			answer, ok := fastmcp.InputResponse[*mcp.CreateMessageResult](ctx, "capital_question")
			if !ok {
				return "", fastmcp.NeedInput(mcp.InputRequestMap{"capital_question": &mcp.CreateMessageParams{
					Messages:  []*mcp.SamplingMessage{{Role: "user", Content: fastmcp.Text("What is the capital of France?")}},
					MaxTokens: 100,
				}})
			}
			return "Sampling response: " + contentText(answer.Content), nil
		},
		fastmcp.Description("Asks the client's model a question with an input-required result"))
	fastmcp.AddTool(s, "test_input_required_result_list_roots",
		func(ctx context.Context, _ none) (string, error) {
			answer, ok := fastmcp.InputResponse[*mcp.ListRootsResult](ctx, "client_roots")
			if !ok {
				return "", fastmcp.NeedInput(mcp.InputRequestMap{"client_roots": &mcp.ListRootsParams{}})
			}
			return describeRoots(answer), nil
		},
		fastmcp.Description("Asks for the client's roots with an input-required result"))
	fastmcp.AddTool(s, "test_input_required_result_multiple_inputs",
		func(ctx context.Context, _ none) (string, error) {
			name, hasName := fastmcp.InputResponse[*mcp.ElicitResult](ctx, "user_name")
			greeting, hasGreeting := fastmcp.InputResponse[*mcp.CreateMessageResult](ctx, "greeting")
			roots, hasRoots := fastmcp.InputResponse[*mcp.ListRootsResult](ctx, "client_roots")
			if !hasName || !hasGreeting || !hasRoots {
				return "", fastmcp.NeedInput(mcp.InputRequestMap{
					"user_name": &mcp.ElicitParams{
						Mode:    "form",
						Message: "What is your name?",
						RequestedSchema: &jsonschema.Schema{
							Type:       "object",
							Properties: map[string]*jsonschema.Schema{"name": {Type: "string"}},
							Required:   []string{"name"},
						},
					},
					"greeting": &mcp.CreateMessageParams{
						Messages:  []*mcp.SamplingMessage{{Role: "user", Content: fastmcp.Text("Generate a greeting")}},
						MaxTokens: 50,
					},
					"client_roots": &mcp.ListRootsParams{},
				})
			}
			return fmt.Sprintf("Received %s from %v: %s; %s", contentText(greeting.Content), name.Content["name"], describeRoots(roots), name.Action), nil
		},
		fastmcp.Description("Asks for an elicitation, a sampling result, and the roots in one round"))
}

// contentText returns the text of c, or its type when c is not text.
func contentText(c mcp.Content) string {
	if text, ok := c.(*mcp.TextContent); ok {
		return text.Text
	}
	return fmt.Sprintf("%T", c)
}

// describeRoots lists the URIs of the roots the client answered with.
//
//nolint:staticcheck // SA1019: see above
func describeRoots(answer *mcp.ListRootsResult) string {
	uris := make([]string, len(answer.Roots))
	for i, root := range answer.Roots {
		uris[i] = root.URI
	}
	return fmt.Sprintf("Roots: %d (%s)", len(uris), strings.Join(uris, ", "))
}

// greeting asks the client's model for a short greeting. The scenarios test
// sampling, which 2026-07-28 deprecates.
//
//nolint:staticcheck // SA1019: see above
func greeting() *mcp.CreateMessageParams {
	return &mcp.CreateMessageParams{
		Messages:  []*mcp.SamplingMessage{{Role: "user", Content: fastmcp.Text("Generate a short greeting")}},
		MaxTokens: 50,
	}
}

// addCapabilityTools adds the tools of the scenarios that check the server
// asks a client only for input it declared a capability for (SEP-2322 and
// SEP-2575).
func addCapabilityTools(s *fastmcp.Server) {
	fastmcp.AddTool(s, "test_missing_capability",
		func(ctx context.Context, _ none) (string, error) {
			if fastmcp.ClientCapabilities(ctx).Sampling != nil { //nolint:staticcheck // SA1019: the scenario tests sampling
				return "Client declared the sampling capability; tool executed.", nil
			}
			// fastmcp refuses to send this request to a client that did
			// not declare sampling, with the error the scenario expects.
			return "", fastmcp.NeedInput(mcp.InputRequestMap{"greeting": greeting()})
		},
		fastmcp.Description("Requires the sampling client capability; used to verify MissingRequiredClientCapabilityError (-32021) (SEP-2575)"))
	fastmcp.AddTool(s, "test_input_required_result_capabilities",
		func(ctx context.Context, _ none) (string, error) {
			if asked, _ := fastmcp.State[bool](ctx, "asked"); asked {
				return "Capability-aware input requests fulfilled", nil
			}
			caps := fastmcp.ClientCapabilities(ctx)
			requests := mcp.InputRequestMap{}
			if caps.Elicitation != nil {
				requests["user_name"] = &mcp.ElicitParams{
					Mode:    "form",
					Message: "What is your name?",
					RequestedSchema: &jsonschema.Schema{
						Type:       "object",
						Properties: map[string]*jsonschema.Schema{"name": {Type: "string"}},
					},
				}
			}
			if caps.Sampling != nil { //nolint:staticcheck // SA1019: the scenario tests sampling
				requests["greeting"] = greeting()
			}
			if len(requests) == 0 {
				return "No declared client capability supports an in-band input request", nil
			}
			// A bool always marshals, so SetState cannot fail.
			_ = fastmcp.SetState(ctx, "asked", true)
			return "", fastmcp.NeedInput(requests)
		},
		fastmcp.Description("Asks only for the input the client declared capabilities for"))
}

func confirm(ctx context.Context, _ none) (string, error) {
	answer, err := fastmcp.Elicit[confirmForm](ctx, "confirm", "Please confirm")
	if err != nil {
		return "", err
	}
	if !answer.Accepted() {
		return "not confirmed", nil
	}
	return "state-ok: requestState received and confirmation accepted", nil
}

type templateParams struct {
	ID string `json:"id"`
}

type templateData struct {
	ID           string `json:"id"`
	TemplateTest bool   `json:"templateTest"`
	Data         string `json:"data"`
}

func addResources(s *fastmcp.Server) {
	fastmcp.AddResource(s, "test://static-text",
		func(context.Context) (string, error) {
			return "This is the content of the static text resource.", nil
		},
		fastmcp.Description("A static text resource for testing"))
	fastmcp.AddResource(s, "test://static-binary",
		func(context.Context) ([]byte, error) { return imagePNG, nil },
		fastmcp.Description("A static binary resource (image) for testing"),
		fastmcp.MIMEType("image/png"))
	fastmcp.AddResourceTemplate(s, "test://template/{id}/data",
		func(_ context.Context, p templateParams) (templateData, error) {
			return templateData{ID: p.ID, TemplateTest: true, Data: "Data for ID: " + p.ID}, nil
		},
		fastmcp.Description("A resource template with parameter substitution"))
}

type promptArgs struct {
	Arg1 string `json:"arg1" jsonschema:"First test argument"`
	Arg2 string `json:"arg2" jsonschema:"Second test argument"`
}

type embedArgs struct {
	ResourceURI string `json:"resourceUri" jsonschema:"URI of the resource to embed"`
}

func addPrompts(s *fastmcp.Server) {
	fastmcp.AddPrompt(s, "test_simple_prompt",
		func(context.Context, none) (string, error) {
			return "This is a simple prompt for testing.", nil
		},
		fastmcp.Title("Simple Test Prompt"),
		fastmcp.Description("A simple prompt without arguments"))
	fastmcp.AddPrompt(s, "test_prompt_with_arguments",
		func(_ context.Context, a promptArgs) (string, error) {
			return fmt.Sprintf("Prompt with arguments: arg1='%s', arg2='%s'", a.Arg1, a.Arg2), nil
		},
		fastmcp.Title("Prompt With Arguments"),
		fastmcp.Description("A prompt with required arguments"),
		fastmcp.Complete("arg1", func(_ context.Context, value string, _ map[string]string) ([]string, error) {
			return []string{value + "-one", value + "-two"}, nil
		}))
	fastmcp.AddPrompt(s, "test_prompt_with_embedded_resource",
		func(_ context.Context, a embedArgs) ([]*mcp.PromptMessage, error) {
			return []*mcp.PromptMessage{
				{Role: "user", Content: &mcp.EmbeddedResource{Resource: &mcp.ResourceContents{
					URI:      a.ResourceURI,
					MIMEType: "text/plain",
					Text:     "Embedded resource content for testing.",
				}}},
				{Role: "user", Content: fastmcp.Text("Please process the embedded resource above.")},
			}, nil
		},
		fastmcp.Title("Prompt With Embedded Resource"),
		fastmcp.Description("A prompt that includes an embedded resource"))
	fastmcp.AddPrompt(s, "test_prompt_with_image",
		func(context.Context, none) ([]*mcp.PromptMessage, error) {
			return []*mcp.PromptMessage{
				{Role: "user", Content: fastmcp.Image(imagePNG, "image/png")},
				{Role: "user", Content: fastmcp.Text("Please analyze the image above.")},
			}, nil
		},
		fastmcp.Title("Prompt With Image"),
		fastmcp.Description("A prompt that includes image content"))
	fastmcp.AddPrompt(s, "test_input_required_result_prompt",
		func(ctx context.Context, _ none) (string, error) {
			answer, err := fastmcp.Elicit[contextForm](ctx, "user_context", "Please provide context for the prompt")
			if err != nil {
				return "", err
			}
			return "Context: " + answer.Value.Context, nil
		},
		fastmcp.Description("Asks for context with an input-required result"))
}
