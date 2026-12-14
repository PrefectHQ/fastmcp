package main

import (
	"slices"
	"testing"

	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestTagRouting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		strategy  string
		tools     []string
		resources int
	}{
		{"admin", []string{"create_user", "get_admin_stats"}, 3},
		{"exclude", []string{"create_user"}, 3},
		{"pattern", []string{"create_user", "get_admin_stats", "get_users", "health_check"}, 1},
		{"all", []string{"create_user"}, 4},
	} {
		t.Run(tc.strategy, func(t *testing.T) {
			t.Parallel()
			c := fastmcptest.Connect(t, routed(tc.strategy))
			tools, err := c.ListTools(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, tool := range tools {
				names = append(names, tool.Name)
			}
			slices.Sort(names)
			if !slices.Equal(names, tc.tools) {
				t.Errorf("tools %v", names)
			}
			resources, err := c.ListResources(t.Context())
			if err != nil || len(resources) != tc.resources {
				t.Fatalf("got %v, %v", resources, err)
			}
		})
	}
}
