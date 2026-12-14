package main

import (
	"errors"
	"slices"
	"testing"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestNames(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	names, err := client.CallToolAs[[]string](t.Context(), c, "name_shrimp", namesArgs{Tank: tank{Shrimp: []shrimp{{Name: "Pip"}}}, ExtraNames: []string{"Red"}})
	if err != nil || !slices.Equal(names, []string{"Pip", "Red"}) {
		t.Fatalf("got %v, %v", names, err)
	}
	_, err = c.CallTool(t.Context(), "name_shrimp", namesArgs{Tank: tank{Shrimp: []shrimp{{Name: "Way too long"}}}, ExtraNames: []string{}})
	var toolErr *client.ToolCallError
	if !errors.As(err, &toolErr) {
		t.Fatalf("expected a validation error, got %v", err)
	}
}
