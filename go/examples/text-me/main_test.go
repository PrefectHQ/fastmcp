package main

import (
	"testing"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestServer(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	for _, step := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"textme", map[string]any{"text_content": "Meet at noon"}, "Queued message 1"},
		{"outbox", map[string]any{}, "Meet at noon"},
	} {
		got, err := client.CallToolAs[string](t.Context(), c, step.tool, step.args)
		if err != nil || got != step.want {
			t.Fatalf("%s = %q, %v, want %q", step.tool, got, err, step.want)
		}
	}
}
