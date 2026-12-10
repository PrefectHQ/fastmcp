package fastmcp

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	neturl "net/url"
	"reflect"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/must"
	"github.com/prefectlabs/fastmcp-go/internal/schema"
)

// Elicited is the client's answer to [Elicit].
type Elicited[T any] struct {
	// Action is "accept" when the user submitted the form, "decline" when
	// they refused, and "cancel" when they dismissed it without choosing.
	Action string
	// Value is the submitted form when Action is "accept", and the zero
	// value otherwise.
	Value T
}

// Accepted reports whether the user submitted the form.
func (e Elicited[T]) Accepted() bool { return e.Action == "accept" }

// Elicit asks the client to fill in a form whose fields are those of T. The
// id names the question within this call, so it must differ between the
// questions one handler asks, and message is shown to the user.
//
// The first time a handler reaches Elicit, Elicit returns an error that the
// handler returns as it is; the call ends with a request for input. When
// the client calls again with the answer, the handler runs from the top,
// and Elicit returns the answer. Values stored with [SetState] carry over
// to that run.
//
// When the client did not declare the elicitation capability, the call
// fails with the protocol's missing-capability error, as with [NeedInput].
//
// Elicit returns an [*Error] when the client accepts with a form that does
// not match T's schema. Defaults from `default` tags fill in missing
// fields.
//
// T must be a struct whose fields are all strings, numbers, booleans, or
// lists of strings from a fixed set. Elicit panics for any other T, because
// the protocol allows no other form. The field tags that shape the form are
// described in docs/elicitation.md; the main ones are `enum` with
// `enumtitles` for a choice with display names, `enum` on a []string for a
// multi-select, and `format`, `minimum`, `maximum`, `minlength`, `maxlength`,
// `minitems`, and `maxitems`.
func Elicit[T any](ctx context.Context, id, message string) (Elicited[T], error) {
	return elicitForm[T](ctx, id, message, elicitSchema[T]())
}

// elicitForm asks for a form with schema sch, and decodes the answer as T.
func elicitForm[T any](ctx context.Context, id, message string, sch *schema.Schema) (Elicited[T], error) {
	if r, ok := requestFrom(ctx); ok {
		if result, ok := r.answer(id); ok {
			return decodeAnswer[T](sch, id, result)
		}
	}
	return Elicited[T]{}, NeedInput(mcp.InputRequestMap{id: &mcp.ElicitParams{
		Mode:            "form",
		Message:         message,
		RequestedSchema: sch.JSON(),
	}})
}

func elicitSchema[T any]() *schema.Schema {
	name := reflect.TypeFor[T]().String()
	sch, err := schema.ForForm[T]()
	if err != nil {
		panic(fmt.Sprintf("fastmcp: Elicit[%s]: %v", name, err))
	}
	if !sch.IsFlat() {
		panic(fmt.Sprintf("fastmcp: Elicit[%s]: the type must be a struct whose fields are all strings, numbers, booleans, or lists of choices", name))
	}
	return sch
}

// valueForm is the form of the shorthand functions: one field named "value".
type valueForm[V any] struct {
	Value V `json:"value"`
}

// ElicitValue asks the client for a single value, in a form with one field
// named "value". Use it for a confirmation (V is bool) or a free answer. It
// works as [Elicit] does: the first round ends with a request for input, and
// the retry returns the answer.
//
// V is a string, bool, int, int64, or float64.
func ElicitValue[V string | bool | int | int64 | float64](ctx context.Context, id, message string) (Elicited[V], error) {
	form, err := elicitForm[valueForm[V]](ctx, id, message, elicitSchema[valueForm[V]]())
	return Elicited[V]{Action: form.Action, Value: form.Value.Value}, err
}

// Choice is one option of [ElicitChoice] and [ElicitChoices]: Value is what
// the handler gets back, and Title is what the user sees. An empty Title
// shows the Value.
type Choice struct {
	Value string
	Title string
}

// ElicitChoice asks the client to pick exactly one of choices, and returns
// the Value of the one picked. The form's field is a titled enum, the
// shape SEP-1330 gives single-select choices. It returns an [*Error] when
// choices is empty, has an empty Value, or repeats a Value.
func ElicitChoice(ctx context.Context, id, message string, choices ...Choice) (Elicited[string], error) {
	sch, err := choiceSchema(false, choices)
	if err != nil {
		return Elicited[string]{}, err
	}
	form, err := elicitForm[valueForm[string]](ctx, id, message, sch)
	return Elicited[string]{Action: form.Action, Value: form.Value.Value}, err
}

// ElicitChoices asks the client to pick any number of choices, including
// none, and returns the Value of each one picked. The form's field is an
// array of titled enum items, the shape SEP-1330 gives multi-select
// choices. It returns an [*Error] when choices is empty, has an empty Value,
// or repeats a Value.
func ElicitChoices(ctx context.Context, id, message string, choices ...Choice) (Elicited[[]string], error) {
	sch, err := choiceSchema(true, choices)
	if err != nil {
		return Elicited[[]string]{}, err
	}
	form, err := elicitForm[valueForm[[]string]](ctx, id, message, sch)
	return Elicited[[]string]{Action: form.Action, Value: form.Value.Value}, err
}

// choiceSchema builds the form of [ElicitChoice], or of [ElicitChoices]
// when multi is true.
func choiceSchema(multi bool, choices []Choice) (*schema.Schema, error) {
	if len(choices) == 0 {
		return nil, Errorf("a choice question needs at least one choice")
	}
	options := make([]*jsonschema.Schema, len(choices))
	seen := map[string]bool{}
	for i, c := range choices {
		if c.Value == "" {
			return nil, Errorf("a choice has an empty Value")
		}
		if seen[c.Value] {
			return nil, Errorf("the choice %q is listed twice", c.Value)
		}
		seen[c.Value] = true
		var value any = c.Value
		options[i] = &jsonschema.Schema{Const: &value, Title: cmp.Or(c.Title, c.Value)}
	}
	field := &jsonschema.Schema{Type: "string", OneOf: options}
	if multi {
		field = &jsonschema.Schema{Type: "array", Items: &jsonschema.Schema{AnyOf: options}}
	}
	return must.Value(schema.From(&jsonschema.Schema{
		Type:                 "object",
		Properties:           map[string]*jsonschema.Schema{"value": field},
		Required:             []string{"value"},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	})), nil
}

// ElicitURL asks the client to send the user to url, for something a form
// cannot carry, such as signing in with a third party or entering a payment.
// The user's data goes to url and never through the client or the model.
// message tells the user why.
//
// The answer's Action is "accept" when the user agreed to open the URL, which
// says nothing about whether they finished; "decline" and "cancel" mean they
// did not. Value is always empty. The client must have declared URL-mode
// elicitation, or the call fails with the protocol's missing-capability
// error. ElicitURL returns an [*Error] when url is not an absolute http or
// https URL, or carries a user name or password.
func ElicitURL(ctx context.Context, id, message, url string) (Elicited[struct{}], error) {
	if r, ok := requestFrom(ctx); ok {
		if result, ok := r.answer(id); ok {
			return Elicited[struct{}]{Action: result.Action}, nil
		}
	}
	if u, err := neturl.Parse(url); err != nil || u.Host == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" {
		return Elicited[struct{}]{}, Errorf("ElicitURL needs an absolute http or https URL without credentials, not %q", url)
	}
	return Elicited[struct{}]{}, NeedInput(mcp.InputRequestMap{id: &mcp.ElicitParams{
		Mode:    "url",
		Message: message,
		URL:     url,
	}})
}

// decodeAnswer validates an accepted form against sch, filling defaults,
// and decodes it as T. The form comes from the client, so a mismatch is an
// error the client sees.
func decodeAnswer[T any](sch *schema.Schema, id string, result *mcp.ElicitResult) (Elicited[T], error) {
	answer := Elicited[T]{Action: result.Action}
	if !answer.Accepted() {
		return answer, nil
	}
	raw, err := sch.Apply(must.Value(json.Marshal(result.Content)))
	if err == nil {
		err = json.Unmarshal(raw, &answer.Value)
	}
	if err != nil {
		return Elicited[T]{}, Errorf("the answer to elicitation %q does not match its schema: %w", id, err)
	}
	return answer, nil
}
