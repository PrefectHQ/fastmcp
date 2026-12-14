package main

import (
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestReadAfterWrite(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	id, err := client.CallToolAs[fastmcp.SessionID](t.Context(), c, "create_session", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.CallTool(t.Context(), "set_value", setArgs{SessionID: id, Key: "theme", Value: "dark"}); err != nil {
		t.Fatal(err)
	}
	got, err := client.CallToolAs[string](t.Context(), c, "get_value", getArgs{SessionID: id, Key: "theme"})
	if err != nil || got != "'theme' = 'dark'" {
		t.Fatalf("got %q, %v", got, err)
	}
}
