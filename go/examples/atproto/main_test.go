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
		{"search", map[string]any{"query": "rust"}, "Ada: Learning Rust"},
		{"post", map[string]any{"text": "New post"}, "Draft: New post"},
		{"search", map[string]any{"query": "New post"}, ""},
	} {
		got, err := client.CallToolAs[string](t.Context(), c, step.tool, step.args)
		if err != nil || got != step.want {
			t.Fatalf("%s = %q, %v, want %q", step.tool, got, err, step.want)
		}
	}
	for _, uri := range []string{"atproto://profile/status", "atproto://timeline", "atproto://notifications"} {
		page, err := c.ReadResource(t.Context(), uri)
		if err != nil {
			t.Fatal(err)
		}
		if page.Contents[0].Text == "" {
			t.Fatalf("empty resource %s", uri)
		}
	}
}
