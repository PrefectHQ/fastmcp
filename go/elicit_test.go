package fastmcp_test

import (
	"context"
	"fmt"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type Confirm struct {
	Yes bool `json:"yes" jsonschema:"Delete the note"`
}

func deleteNote(ctx context.Context, id string) (string, error) {
	answer, err := fastmcp.Elicit[Confirm](ctx, "confirm", "Delete note "+id+"?")
	if err != nil {
		return "", err
	}
	if !answer.Accepted() || !answer.Value.Yes {
		return "kept " + id, nil
	}
	return "deleted " + id, nil
}

// Called outside a request, as in a unit test, the handler has no answer
// yet, so Elicit returns the error that asks the client for one.
func ExampleElicit() {
	_, err := deleteNote(context.Background(), "7")
	fmt.Println(err)
	// Output: fastmcp: the handler needs 1 inputs from the client
}
