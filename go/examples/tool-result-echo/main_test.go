package main

import (
	"testing"

	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestEchoMetadata(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	res, err := c.CallTool(t.Context(), "echo", textArgs{Text: "hé 🦐"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Meta["word_count"] != float64(2) || res.Meta["character_count"] != float64(4) || res.StructuredContent == nil {
		t.Fatalf("got %+v", res)
	}
}
