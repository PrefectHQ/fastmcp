package fastmcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// recorder answers every elicitation with action and content, and keeps the
// request it was asked.
type recorder struct {
	action  string
	content map[string]any
	asked   *mcp.ElicitParams
}

func (r *recorder) handle(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	r.asked = req.Params
	return &mcp.ElicitResult{Action: r.action, Content: r.content}, nil
}

func (r *recorder) client() *mcp.ClientOptions {
	return &mcp.ClientOptions{
		ElicitationHandler: r.handle,
		Capabilities:       &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}, URL: &mcp.URLElicitationCapabilities{}}},
	}
}

// askTool serves a tool that runs ask and returns its text.
func askTool(ask func(context.Context) (string, error)) *fastmcp.Server {
	s := fastmcp.New("asking", quiet(), withTestStateKey())
	fastmcp.AddTool(s, "ask", func(ctx context.Context, _ struct{}) (string, error) { return ask(ctx) })
	return s
}

func resultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("got %T", res.Content[0])
	}
	return text.Text
}

func askedSchema(t *testing.T, r *recorder) string {
	t.Helper()
	raw, err := json.Marshal(r.asked.RequestedSchema)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestElicitValueReturnsTheScalar(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		ask     func(context.Context) (string, error)
		content map[string]any
		want    string
	}{
		{"bool", func(ctx context.Context) (string, error) {
			a, err := fastmcp.ElicitValue[bool](ctx, "q", "Proceed?")
			return fmtAnswer(a, err)
		}, map[string]any{"value": true}, "accept true"},
		{"string", func(ctx context.Context) (string, error) {
			a, err := fastmcp.ElicitValue[string](ctx, "q", "Name?")
			return fmtAnswer(a, err)
		}, map[string]any{"value": "Ada"}, "accept Ada"},
		{"int", func(ctx context.Context) (string, error) {
			a, err := fastmcp.ElicitValue[int](ctx, "q", "How many?")
			return fmtAnswer(a, err)
		}, map[string]any{"value": 3}, "accept 3"},
		{"float", func(ctx context.Context) (string, error) {
			a, err := fastmcp.ElicitValue[float64](ctx, "q", "Ratio?")
			return fmtAnswer(a, err)
		}, map[string]any{"value": 0.5}, "accept 0.5"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &recorder{action: "accept", content: tc.content}
			cs := connectWith(t, askTool(tc.ask), r.client())

			res := callTool(t, cs, "ask", nil)

			if got := resultText(t, res); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func fmtAnswer[V any](a fastmcp.Elicited[V], err error) (string, error) {
	if err != nil {
		return "", err
	}
	raw, _ := json.Marshal(a.Value)
	return a.Action + " " + strings.Trim(string(raw), `"`), nil
}

func TestElicitValueAsksForOneValueField(t *testing.T) {
	t.Parallel()
	r := &recorder{action: "decline"}
	s := askTool(func(ctx context.Context) (string, error) {
		a, err := fastmcp.ElicitValue[bool](ctx, "q", "Proceed?")
		return fmtAnswer(a, err)
	})
	cs := connectWith(t, s, r.client())

	res := callTool(t, cs, "ask", nil)

	want := `{"additionalProperties":false,"properties":{"value":{"type":"boolean"}},"required":["value"],"type":"object"}`
	if got := askedSchema(t, r); got != want || resultText(t, res) != "decline false" {
		t.Fatalf("asked %s, got %q", got, resultText(t, res))
	}
}

var priorities = []fastmcp.Choice{{Value: "low", Title: "Low priority"}, {Value: "high"}}

func TestElicitChoiceAsksAndReturnsTheValue(t *testing.T) {
	t.Parallel()
	r := &recorder{action: "accept", content: map[string]any{"value": "low"}}
	s := askTool(func(ctx context.Context) (string, error) {
		a, err := fastmcp.ElicitChoice(ctx, "q", "Which?", priorities...)
		return fmtAnswer(a, err)
	})
	cs := connectWith(t, s, r.client())

	res := callTool(t, cs, "ask", nil)

	want := `{"additionalProperties":false,"properties":{"value":{"oneOf":[{"const":"low","title":"Low priority"},{"const":"high","title":"high"}],"type":"string"}},"required":["value"],"type":"object"}`
	if got := askedSchema(t, r); got != want || resultText(t, res) != "accept low" {
		t.Fatalf("asked %s, got %q", got, resultText(t, res))
	}
}

func TestElicitChoicesAsksAndReturnsTheValues(t *testing.T) {
	t.Parallel()
	r := &recorder{action: "accept", content: map[string]any{"value": []any{"low", "high"}}}
	s := askTool(func(ctx context.Context) (string, error) {
		a, err := fastmcp.ElicitChoices(ctx, "q", "Which?", priorities...)
		return fmtAnswer(a, err)
	})
	cs := connectWith(t, s, r.client())

	res := callTool(t, cs, "ask", nil)

	want := `{"additionalProperties":false,"properties":{"value":{"items":{"anyOf":[{"const":"low","title":"Low priority"},{"const":"high","title":"high"}]},"type":"array"}},"required":["value"],"type":"object"}`
	if got := askedSchema(t, r); got != want || resultText(t, res) != `accept ["low","high"]` {
		t.Fatalf("asked %s, got %q", got, resultText(t, res))
	}
}

func TestChoiceQuestionsRefuseBadChoices(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		choices []fastmcp.Choice
		want    string
	}{
		{"none", nil, "a choice question needs at least one choice"},
		{"empty value", []fastmcp.Choice{{Value: ""}, {Value: "b"}}, "a choice has an empty Value"},
		{"repeated", []fastmcp.Choice{{Value: "a"}, {Value: "a"}}, `the choice "a" is listed twice`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, single := fastmcp.ElicitChoice(t.Context(), "q", "Which?", tc.choices...)
			_, multi := fastmcp.ElicitChoices(t.Context(), "q", "Which?", tc.choices...)

			for _, err := range []error{single, multi} {
				if e, ok := errors.AsType[*fastmcp.Error](err); !ok || !strings.Contains(e.Error(), tc.want) {
					t.Fatalf("got %v", err)
				}
			}
		})
	}
}

type multiForm struct {
	Tags   []string `json:"tags" enum:"a,b,c" minitems:"1"`
	Email  string   `json:"email" format:"email"`
	Rating string   `json:"rating" enum:"1,2" enumtitles:"Poor,Good"`
}

func TestElicitReturnsAMultiSelectForm(t *testing.T) {
	t.Parallel()
	r := &recorder{action: "accept", content: map[string]any{"tags": []any{"a", "c"}, "email": "ada@example.com", "rating": "2"}}
	s := askTool(func(ctx context.Context) (string, error) {
		a, err := fastmcp.Elicit[multiForm](ctx, "q", "Details?")
		if err != nil {
			return "", err
		}
		return strings.Join(a.Value.Tags, "+") + " " + a.Value.Email + " " + a.Value.Rating, nil
	})
	cs := connectWith(t, s, r.client())

	res := callTool(t, cs, "ask", nil)

	if got := resultText(t, res); got != "a+c ada@example.com 2" {
		t.Fatalf("got %q; asked %s", got, askedSchema(t, r))
	}
}

func TestElicitURLSendsTheURLAndReturnsTheAction(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"accept", "decline", "cancel"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			r := &recorder{action: action}
			s := askTool(func(ctx context.Context) (string, error) {
				a, err := fastmcp.ElicitURL(ctx, "link", "Sign in to continue.", "https://example.com/auth?x=1")
				if err != nil {
					return "", err
				}
				return a.Action, nil
			})
			cs := connectWith(t, s, r.client())

			res := callTool(t, cs, "ask", nil)

			asked := r.asked
			if resultText(t, res) != action || asked.Mode != "url" || asked.URL != "https://example.com/auth?x=1" ||
				asked.Message != "Sign in to continue." || asked.ElicitationID != "" {
				t.Fatalf("got %q; asked %+v", resultText(t, res), asked)
			}
		})
	}
}

func TestElicitURLNeedsURLModeCapability(t *testing.T) {
	t.Parallel()
	r := &recorder{action: "accept"}
	opts := r.client()
	opts.Capabilities = &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}}}
	s := askTool(func(ctx context.Context) (string, error) {
		_, err := fastmcp.ElicitURL(ctx, "link", "Sign in.", "https://example.com")
		return "", err
	})
	cs := connectWith(t, s, opts)

	_, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "ask"})

	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpcErr.Code != mcp.CodeMissingRequiredClientCapabilities || string(rpcErr.Data) != `{"requiredCapabilities":{"elicitation":{"url":{}}}}` {
		t.Fatalf("got %v", err)
	}
}

func TestElicitURLRefusesAURLThatIsNotAbsoluteHTTP(t *testing.T) {
	t.Parallel()
	for _, url := range []string{"", "/auth", "ftp://example.com/", "https://", "://bad", "https://user:pw@example.com/"} {
		t.Run(url, func(t *testing.T) {
			t.Parallel()
			_, err := fastmcp.ElicitURL(t.Context(), "link", "Sign in.", url)

			if _, ok := errors.AsType[*fastmcp.Error](err); !ok {
				t.Fatalf("got %v", err)
			}
		})
	}
}
