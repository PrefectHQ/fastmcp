//nolint:staticcheck // SA1019: sampling and roots are deprecated in 2026-07-28 and still supported; see SEP-2577.
package client

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// WithSamplingHandler sets the handler that answers a server's requests
// for a model completion, including those in the input requests of a tool
// call, prompt, or resource read, as Python FastMCP's sampling_handler
// does. messages are the conversation to complete, and params the whole
// request. The client advertises the sampling capability only when this
// option or [WithSamplingToolsHandler] is given; the last one given is
// used. The client calls the handler from several goroutines at once when
// a server sends several input requests, or when calls run in parallel, so
// the handler must be safe for concurrent use.
func WithSamplingHandler(h func(ctx context.Context, messages []*mcp.SamplingMessage, params *mcp.CreateMessageParams) (*mcp.CreateMessageResult, error)) Option {
	return func(s *settings) {
		s.sdk.CreateMessageHandler = func(ctx context.Context, req *mcp.CreateMessageRequest) (*mcp.CreateMessageResult, error) {
			return h(ctx, req.Params.Messages, req.Params)
		}
		s.sdk.CreateMessageWithToolsHandler = nil
	}
}

// WithSamplingToolsHandler is [WithSamplingHandler] for a handler that
// supports tools in sampling requests, whose messages can carry several
// content blocks. The client advertises the sampling tools capability,
// filling in tools when [WithCapabilities] declares sampling without it.
// The handler must be safe for concurrent use, as [WithSamplingHandler]
// says.
func WithSamplingToolsHandler(h func(ctx context.Context, messages []*mcp.SamplingMessageV2, params *mcp.CreateMessageWithToolsParams) (*mcp.CreateMessageWithToolsResult, error)) Option {
	return func(s *settings) {
		s.sdk.CreateMessageWithToolsHandler = func(ctx context.Context, req *mcp.CreateMessageWithToolsRequest) (*mcp.CreateMessageWithToolsResult, error) {
			return h(ctx, req.Params.Messages, req.Params)
		}
		s.sdk.CreateMessageHandler = nil
	}
}
