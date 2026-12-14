package main

import (
	"testing"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestAdd(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	got, err := client.CallToolAs[int](t.Context(), c, "add", numbers{A: 4, B: 5})
	if err != nil || got != 9 {
		t.Fatalf("got %v, %v", got, err)
	}
}
