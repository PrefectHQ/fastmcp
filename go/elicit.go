package fastmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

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
// T must be a struct whose fields are all strings, numbers, or booleans.
// Elicit panics for any other T, because the protocol allows no other form.
func Elicit[T any](ctx context.Context, id, message string) (Elicited[T], error) {
	sch := elicitSchema[T]()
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
	sch, err := schema.For[T]()
	if err != nil {
		panic(fmt.Sprintf("fastmcp: Elicit[%s]: %v", name, err))
	}
	if !sch.IsFlat() {
		panic(fmt.Sprintf("fastmcp: Elicit[%s]: the type must be a struct whose fields are all strings, numbers, or booleans", name))
	}
	return sch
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
