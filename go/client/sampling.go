//nolint:staticcheck // SA1019: sampling and roots are deprecated in 2026-07-28 and still supported; see SEP-2577.
package client

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// WithSampling sets the handler that answers a server's requests for a
// model completion, including those in the input requests of a tool call,
// prompt, or resource read. The client advertises the sampling capability
// only when this option or [WithSamplingTools] is given; the last one given
// is used. The client calls the handler from several goroutines at once
// when a server sends several input requests, or when calls run in
// parallel, so the handler must be safe for concurrent use.
func WithSampling(h func(context.Context, *mcp.CreateMessageRequest) (*mcp.CreateMessageResult, error)) Option {
	return func(s *settings) {
		s.sdk.CreateMessageHandler = h
		s.sdk.CreateMessageWithToolsHandler = nil
	}
}

// WithSamplingTools is [WithSampling] for a handler that supports tools in
// sampling requests. The client advertises the sampling tools capability,
// filling in tools when [WithCapabilities] declares sampling without it.
// The handler must be safe for concurrent use, as [WithSampling] says.
func WithSamplingTools(h func(context.Context, *mcp.CreateMessageWithToolsRequest) (*mcp.CreateMessageWithToolsResult, error)) Option {
	return func(s *settings) {
		s.sdk.CreateMessageWithToolsHandler = h
		s.sdk.CreateMessageHandler = nil
	}
}
