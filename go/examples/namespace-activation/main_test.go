package main

import (
	"slices"
	"testing"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestVisibility(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	if _, err := c.CallTool(t.Context(), "list_users", nil); err == nil {
		t.Fatal("admin tools visible at startup")
	}
	if _, err := c.CallTool(t.Context(), "activate_admin", nil); err != nil {
		t.Fatal(err)
	}
	users, err := client.CallToolAs[[]string](t.Context(), c, "list_users", nil)
	if err != nil || !slices.Contains(users, "alice") {
		t.Fatalf("got %v, %v", users, err)
	}
	if _, err := c.CallTool(t.Context(), "deactivate_all", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CallTool(t.Context(), "list_users", nil); err == nil {
		t.Fatal("admin tools still visible")
	}
}
