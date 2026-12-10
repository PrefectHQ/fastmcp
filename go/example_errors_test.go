package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"log/slog"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

type LookupNoteArgs struct {
	ID string `json:"id"`
}

func ExampleError() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "lookup_note", func(_ context.Context, in LookupNoteArgs) (string, error) {
		return "", fastmcp.Errorf("no note has id %q", in.ID)
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	_, err = c.CallTool(ctx, "lookup_note", LookupNoteArgs{ID: "42"})
	fmt.Println(err)
	_ = c.Close()
	// Output: no note has id "42"
}

func ExampleErrorf() {
	err := fastmcp.Errorf("reading note %s: %w", "42", fs.ErrNotExist)

	fmt.Println(err)
	fmt.Println(errors.Is(err, fs.ErrNotExist))
	// Output:
	// reading note 42: file does not exist
	// true
}

func ExampleError_Error() {
	err := fastmcp.Errorf("limit must be at most %d", 50)

	fmt.Println(err.Error())
	// Output: limit must be at most 50
}

func ExampleError_Unwrap() {
	err := fastmcp.Errorf("note store: %w", context.DeadlineExceeded)

	fmt.Println(errors.Unwrap(err))
	fmt.Println(errors.Is(err, context.DeadlineExceeded))
	// Output:
	// note store: context deadline exceeded
	// true
}

func ExampleWithMaskErrorDetails() {
	s := fastmcp.New("notes",
		fastmcp.WithMaskErrorDetails(),
		fastmcp.WithLogger(slog.New(slog.DiscardHandler)))
	fastmcp.AddTool(s, "lookup_note", func(_ context.Context, in LookupNoteArgs) (string, error) {
		if in.ID == "" {
			return "", fastmcp.Errorf("id must not be empty")
		}
		return "", errors.New("dial tcp 10.0.0.7:5432: connection refused")
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	_, err = c.CallTool(ctx, "lookup_note", LookupNoteArgs{ID: ""})
	fmt.Println(err)
	_, err = c.CallTool(ctx, "lookup_note", LookupNoteArgs{ID: "42"})
	fmt.Println(err)
	_ = c.Close()
	// Output:
	// id must not be empty
	// internal error; the server logged the details
}
