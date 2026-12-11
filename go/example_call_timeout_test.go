package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func ExampleCallToolWithTimeout() {
	// A call that runs past the limit is ended with the error that the
	// Timeout option gives.
	_, err := fastmcp.CallToolWithTimeout(context.Background(), "slow", 10*time.Millisecond,
		func(ctx context.Context) (mcp.Result, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})

	fmt.Println(err)
	fmt.Println(errors.Is(err, fastmcp.ErrToolTimeout), errors.Is(err, context.DeadlineExceeded))
	// Output:
	// Tool 'slow' execution timed out after 0.01s
	// true false
}
