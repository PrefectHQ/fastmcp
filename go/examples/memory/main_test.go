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
		{"remember", map[string]any{"contents": []string{"I brew tea", "I bake bread", "I brew black tea"}}, "Saved 3 observations"},
		{"nearest", map[string]any{"query": "black tea"}, "I brew black tea"},
		{"read_profile", map[string]any{}, "I brew tea\nI bake bread\nI brew black tea"},
	} {
		got, err := client.CallToolAs[string](t.Context(), c, step.tool, step.args)
		if err != nil || got != step.want {
			t.Fatalf("%s = %q, %v, want %q", step.tool, got, err, step.want)
		}
	}
}
