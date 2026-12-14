package main

import (
	"testing"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestEcho(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	got, err := client.CallToolAs[string](t.Context(), c, "echo", textArgs{Text: "hello"})
	if err != nil || got != "hello" {
		t.Fatalf("got %v, %v", got, err)
	}
}
