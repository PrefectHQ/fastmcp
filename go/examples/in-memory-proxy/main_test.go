package main

import (
	"testing"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestForwardEcho(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	got, err := client.CallToolAs[string](t.Context(), c, "echo", messageArgs{Message: "hi"})
	if err != nil || got != "Original server echoes: hi" {
		t.Fatalf("got %v, %v", got, err)
	}
}
