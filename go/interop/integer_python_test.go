//go:build interop

package interop_test

import (
	"context"
	"encoding/json"
	"os/exec"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/PrefectHQ/fastmcp/go"
)

func TestToolIntegerArgumentsMatchPython(t *testing.T) {
	t.Parallel()
	ctx := timeout(t)
	cmd := exec.CommandContext(ctx, "uv", "run", "--quiet", "--script", "testdata/integer_python.py")
	cmd.Stderr = t.Output()
	output, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]*int64
	if err = json.Unmarshal(output, &want); err != nil {
		t.Fatal(err)
	}

	if _, ok := want["3.0"]; !ok {
		t.Fatal("Python did not report a result for 3.0")
	}

	type echoArgs struct {
		Count int64 `json:"count"`
	}
	s := fastmcp.New("integers")
	fastmcp.AddTool(s, "echo", func(_ context.Context, args echoArgs) (int64, error) {
		return args.Count, nil
	})
	client := mcp.NewClient(&mcp.Implementation{Name: "interop", Version: "0"}, nil)
	cs, err := client.Connect(ctx, s.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	for number, expected := range want {
		t.Run(number, func(t *testing.T) {
			t.Parallel()
			// Marshaling a Go float would turn 3.0 into 3 before the server sees it.
			arguments := json.RawMessage(`{"count":` + number + `}`)
			res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: arguments})
			if err != nil {
				t.Fatal(err)
			}
			if res.IsError != (expected == nil) {
				t.Fatalf("Go returned isError=%v, Python returned isError=%v", res.IsError, expected == nil)
			}
			if res.IsError {
				return
			}
			raw, err := json.Marshal(res.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Result *int64 `json:"result"`
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got.Result == nil || *got.Result != *expected {
				t.Fatalf("Go returned %s, Python returned %d", raw, *expected)
			}
		})
	}
}
