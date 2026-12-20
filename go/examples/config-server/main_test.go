package main

import (
	"testing"

	"github.com/PrefectHQ/fastmcp/go/client"
	"github.com/PrefectHQ/fastmcp/go/fastmcptest"
)

func TestDebugEcho(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, configured("Sample", true))
	got, err := client.CallToolAs[string](t.Context(), c, "echo_message", messageArgs{Message: "hi"})
	if err != nil || got != "[DEBUG] Echoing: hi" {
		t.Fatalf("got %v, %v", got, err)
	}
}
