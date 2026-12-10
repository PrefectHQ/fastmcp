// Package fastmcptest tests fastmcp servers through a real client in
// memory.
package fastmcptest

import (
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// Connect connects a client to s in memory and closes it when the test
// ends. It fails the test when the connection fails.
func Connect(tb testing.TB, s *fastmcp.Server, opts ...client.Option) *client.Client {
	tb.Helper()
	c, err := client.Connect(tb.Context(), s.InMemory(), opts...)
	if err != nil {
		tb.Fatalf("fastmcptest: connecting to the server: %v", err)
	}
	tb.Cleanup(func() { _ = c.Close() })
	return c
}
