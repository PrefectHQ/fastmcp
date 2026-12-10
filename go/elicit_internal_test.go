package fastmcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/schema"
)

type confirm struct {
	Yes bool `json:"yes" jsonschema:"Delete the note"`
}

type contact struct {
	Name  string `json:"name"`
	Email string `json:"email,omitempty" default:"none"`
	Age   int64  `json:"age,omitempty"`
}

// answered returns the context of a request whose client answered the
// elicitation "q" with result.
func answered(t *testing.T, result *mcp.ElicitResult) context.Context {
	t.Helper()
	return handBuiltContext(t, &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{InputResponses: mcp.InputResponseMap{"q": result}},
	})
}

func TestElicitFirstRoundAsksForInput(t *testing.T) {
	t.Parallel()

	_, err := Elicit[confirm](context.Background(), "confirm", "Delete note 7?")

	need, ok := errors.AsType[*needInputError](err)
	if !ok {
		t.Fatalf("got %v", err)
	}
	params, _ := need.requests["confirm"].(*mcp.ElicitParams)
	if params.Mode != "form" || params.Message != "Delete note 7?" || len(need.requests) != 1 {
		t.Fatalf("got %+v", params)
	}
}

func mustSchemaJSON[T any](t *testing.T) any {
	t.Helper()
	s, err := schema.For[T]()
	if err != nil {
		t.Fatal(err)
	}
	return s.JSON()
}

func TestElicitAsksWithTheTypesSchema(t *testing.T) {
	t.Parallel()

	_, err := Elicit[confirm](context.Background(), "confirm", "Delete note 7?")

	need, _ := errors.AsType[*needInputError](err)
	params, _ := need.requests["confirm"].(*mcp.ElicitParams)
	got := fmt.Sprintf("%v", params.RequestedSchema)
	want := fmt.Sprintf("%v", mustSchemaJSON[confirm](t))
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestElicitDecodesTheAnswer(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		result *mcp.ElicitResult
		want   Elicited[contact]
	}{
		"accepted": {
			&mcp.ElicitResult{Action: "accept", Content: map[string]any{"name": "Ada", "email": "ada@example.com", "age": 36.0}},
			Elicited[contact]{Action: "accept", Value: contact{Name: "Ada", Email: "ada@example.com", Age: 36}},
		},
		"default filled": {
			&mcp.ElicitResult{Action: "accept", Content: map[string]any{"name": "Ada"}},
			Elicited[contact]{Action: "accept", Value: contact{Name: "Ada", Email: "none"}},
		},
		"declined": {
			&mcp.ElicitResult{Action: "decline"},
			Elicited[contact]{Action: "decline"},
		},
		"cancelled": {
			&mcp.ElicitResult{Action: "cancel", Content: map[string]any{"name": "ignored"}},
			Elicited[contact]{Action: "cancel"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := Elicit[contact](answered(t, tc.result), "q", "Who?")
			if err != nil {
				t.Fatal(err)
			}

			if got != tc.want {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestElicitedAccepted(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{"accept": true, "decline": false, "cancel": false}
	for action, want := range cases {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			if got := (Elicited[confirm]{Action: action}).Accepted(); got != want {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestElicitRefusesAnAnswerThatDoesNotMatch(t *testing.T) {
	t.Parallel()
	cases := map[string]map[string]any{
		"missing required":     {},
		"wrong type":           {"name": 7.0},
		"unknown property":     {"name": "Ada", "extra": true},
		"overflows the target": {"name": "Ada", "age": 1e19},
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := answered(t, &mcp.ElicitResult{Action: "accept", Content: content})

			_, err := Elicit[contact](ctx, "q", "Who?")

			shown, ok := errors.AsType[*Error](err)
			if !ok || !strings.HasPrefix(shown.Error(), `the answer to elicitation "q" does not match its schema: `) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestElicitAsksAgainForAnotherID(t *testing.T) {
	t.Parallel()
	ctx := answered(t, &mcp.ElicitResult{Action: "accept", Content: map[string]any{"yes": true}})

	_, err := Elicit[confirm](ctx, "other", "And this one?")

	need, ok := errors.AsType[*needInputError](err)
	if _, asked := need.requests["other"]; !ok || !asked {
		t.Fatalf("got %v", err)
	}
}

type badDefault struct {
	N int `json:"n" default:"not a number"`
}

type nested struct {
	Inner confirm `json:"inner"`
}

func TestElicitPanicsOnATypeItCannotAskFor(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		elicit func()
		want   string
	}{
		"bad default": {
			func() { _, _ = Elicit[badDefault](context.Background(), "q", "?") },
			"fastmcp: Elicit[fastmcp.badDefault]: ",
		},
		"format outside the protocol's": {
			func() {
				_, _ = Elicit[struct {
					ID string `json:"id" format:"uuid"`
				}](context.Background(), "q", "?")
			},
			`fastmcp: Elicit[struct { ID string "json:\"id\" format:\"uuid\"" }]: property "id" has format "uuid"`,
		},
		"nested struct": {
			func() { _, _ = Elicit[nested](context.Background(), "q", "?") },
			"fastmcp: Elicit[fastmcp.nested]: the type must be a struct whose fields are all strings, numbers, booleans, or lists of choices",
		},
		"map": {
			func() { _, _ = Elicit[map[string]string](context.Background(), "q", "?") },
			"fastmcp: Elicit[map[string]string]: the type must be a struct whose fields are all strings, numbers, booleans, or lists of choices",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := recovered(tc.elicit)

			if !strings.HasPrefix(got, tc.want) {
				t.Fatalf("got panic %q", got)
			}
		})
	}
}

// recovered runs f and returns the message it panics with, or "".
func recovered(f func()) (msg string) {
	defer func() { msg = fmt.Sprint(recover()) }()
	f()
	return ""
}

// twoElicits asks two questions with Elicit and counts its runs.
func twoElicits(runs *int) func(context.Context, *request) (string, error) {
	return func(ctx context.Context, _ *request) (string, error) {
		*runs++
		first, err := Elicit[confirm](ctx, "first", "Sure?")
		if err != nil {
			return "", err
		}
		second, err := Elicit[confirm](ctx, "second", "Really sure?")
		if err != nil {
			return "", err
		}
		return fmt.Sprint(first.Value.Yes, second.Value.Yes), nil
	}
}

func TestTwoElicitsCompleteInTwoRounds(t *testing.T) {
	t.Parallel()
	s := New("s")
	runs := 0
	addRoundTool(s, "ask twice", twoElicits(&runs))
	var asked []string
	accept := func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		asked = append(asked, req.Params.Message)
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"yes": true}}, nil
	}
	cs := connectInternal(t, s, &mcp.ClientOptions{ElicitationHandler: accept})

	got := callText(t, cs, "ask twice", nil)

	if got != "true true" || fmt.Sprint(asked) != "[Sure? Really sure?]" || runs != 3 {
		t.Fatalf("got %q, asked %v, %d runs", got, asked, runs)
	}
}

type pickForm struct {
	Tags  []string `json:"tags" enum:"a,b" minitems:"1"`
	Level string   `json:"level" enum:"low,high" enumtitles:"Low,High"`
}

func TestElicitRefusesAnAnswerThatBreaksAFieldConstraint(t *testing.T) {
	t.Parallel()
	cases := map[string]map[string]any{
		"too few selections":   {"tags": []any{}, "level": "low"},
		"selection not listed": {"tags": []any{"z"}, "level": "low"},
		"title for the value":  {"tags": []any{"a"}, "level": "Low"},
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := answered(t, &mcp.ElicitResult{Action: "accept", Content: content})

			_, err := Elicit[pickForm](ctx, "q", "?")

			if _, ok := errors.AsType[*Error](err); !ok {
				t.Fatalf("got %v", err)
			}
		})
	}
}

//nolint:staticcheck // SA1019: sampling and roots are deprecated in 2026-07-28 and still supported.
func TestInputResponseReadsEachKindOfAnswer(t *testing.T) {
	t.Parallel()
	ctx := handBuiltContext(t, &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{InputResponses: mcp.InputResponseMap{
		"form":   &mcp.ElicitResult{Action: "accept"},
		"sample": &mcp.CreateMessageResult{Model: "m"},
		"roots":  &mcp.ListRootsResult{Roots: []*mcp.Root{{URI: "file:///a"}}},
	}}})

	form, formOK := InputResponse[*mcp.ElicitResult](ctx, "form")
	sample, sampleOK := InputResponse[*mcp.CreateMessageResult](ctx, "sample")
	roots, rootsOK := InputResponse[*mcp.ListRootsResult](ctx, "roots")
	_, wrongType := InputResponse[*mcp.ListRootsResult](ctx, "form")
	_, missing := InputResponse[*mcp.ListRootsResult](ctx, "nothing")
	_, outsideRequest := InputResponse[*mcp.ListRootsResult](t.Context(), "roots")

	if !formOK || form.Action != "accept" || !sampleOK || sample.Model != "m" || !rootsOK || roots.Roots[0].URI != "file:///a" ||
		wrongType || missing || outsideRequest {
		t.Fatalf("got %v %v %v %v %v %v", formOK, sampleOK, rootsOK, wrongType, missing, outsideRequest)
	}
}

// go-sdk decodes every sampling answer as a result with tools, so
// InputResponse converts between the two sampling result types.
//
//nolint:staticcheck // SA1019: sampling is deprecated in 2026-07-28 and still supported.
func TestInputResponseConvertsBetweenSamplingResults(t *testing.T) {
	t.Parallel()
	text := &mcp.TextContent{Text: "Paris"}
	ctx := handBuiltContext(t, &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{InputResponses: mcp.InputResponseMap{
		"one":    &mcp.CreateMessageWithToolsResult{Model: "m", Role: "assistant", Content: []mcp.Content{text}},
		"two":    &mcp.CreateMessageWithToolsResult{Model: "m", Role: "assistant", Content: []mcp.Content{text, text}},
		"plain":  &mcp.CreateMessageResult{Model: "m", Role: "assistant", Content: text},
		"elicit": &mcp.ElicitResult{Action: "accept"},
		"tool":   &mcp.CreateMessageWithToolsResult{Model: "m", Role: "assistant", Content: []mcp.Content{&mcp.ToolUseContent{Name: "t"}}},
		"empty":  &mcp.CreateMessageWithToolsResult{Model: "m", Role: "assistant"},
	}}})

	single, singleOK := InputResponse[*mcp.CreateMessageResult](ctx, "one")
	_, twoAsPlain := InputResponse[*mcp.CreateMessageResult](ctx, "two")
	multi, multiOK := InputResponse[*mcp.CreateMessageWithToolsResult](ctx, "two")
	wrapped, wrappedOK := InputResponse[*mcp.CreateMessageWithToolsResult](ctx, "plain")
	_, elicitAsSample := InputResponse[*mcp.CreateMessageResult](ctx, "elicit")
	_, toolUseAsPlain := InputResponse[*mcp.CreateMessageResult](ctx, "tool")
	_, emptyAsPlain := InputResponse[*mcp.CreateMessageResult](ctx, "empty")

	if !singleOK || single.Content != text || single.Model != "m" || twoAsPlain ||
		!multiOK || len(multi.Content) != 2 || !wrappedOK || wrapped.Content[0] != text || elicitAsSample || toolUseAsPlain || emptyAsPlain {
		t.Fatalf("got %v %v %v %v %v", singleOK, twoAsPlain, multiOK, wrappedOK, elicitAsSample)
	}
}
