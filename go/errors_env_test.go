package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// brokenToolServer is a server whose tool "fail" fails with "disk on fire",
// built with opts.
func brokenToolServer(opts ...fastmcp.ServerOption) *fastmcp.Server {
	s := fastmcp.New("web", append([]fastmcp.ServerOption{withTestStateKey(), quiet()}, opts...)...)
	fastmcp.AddTool(s, "fail", func(context.Context, struct{}) (string, error) { return "", errors.New("disk on fire") })
	return s
}

func TestTheMaskVariableDecidesWhetherErrorDetailsReachTheClient(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		opts []fastmcp.ServerOption
		want string
	}{
		"unset":                {[]fastmcp.ServerOption{env(nil)}, "Error calling tool 'fail': disk on fire"},
		"true":                 {[]fastmcp.ServerOption{env(map[string]string{"FASTMCP_MASK_ERROR_DETAILS": "yes"})}, "Error calling tool 'fail'"},
		"false":                {[]fastmcp.ServerOption{env(map[string]string{"FASTMCP_MASK_ERROR_DETAILS": "OFF"})}, "Error calling tool 'fail': disk on fire"},
		"unreadable, but set":  {[]fastmcp.ServerOption{env(map[string]string{"FASTMCP_MASK_ERROR_DETAILS": "maybe"}), fastmcp.WithMaskErrorDetails()}, "Error calling tool 'fail'"},
		"option over variable": {[]fastmcp.ServerOption{env(map[string]string{"FASTMCP_MASK_ERROR_DETAILS": "false"}), fastmcp.WithMaskErrorDetails()}, "Error calling tool 'fail'"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cs := connect(t, brokenToolServer(c.opts...))

			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "fail"})

			if err != nil || textOf(t, res) != c.want {
				t.Fatalf("got %q, %v", textOf(t, res), err)
			}
		})
	}
}

func TestNewPanicsOnAnUnreadableMaskVariable(t *testing.T) {
	t.Parallel()
	defer func() {
		want := `fastmcp: FASTMCP_MASK_ERROR_DETAILS is "enabled"; want 1, true, t, yes, y, on, 0, false, f, no, n, or off, in any case`
		if p := recover(); fmt.Sprint(p) != want {
			t.Fatalf("got %v", p)
		}
	}()

	fastmcp.New("web", env(map[string]string{"FASTMCP_MASK_ERROR_DETAILS": "enabled"}))
}

// TestNewPanicsOnAnEmptyMaskVariable sets the process environment, so it
// cannot run in parallel.
func TestNewPanicsOnAnEmptyMaskVariable(t *testing.T) {
	t.Setenv("FASTMCP_MASK_ERROR_DETAILS", "")
	defer func() {
		want := `fastmcp: FASTMCP_MASK_ERROR_DETAILS is ""; want 1, true, t, yes, y, on, 0, false, f, no, n, or off, in any case`
		if p := recover(); fmt.Sprint(p) != want {
			t.Fatalf("got %v", p)
		}
	}()

	fastmcp.New("web", withTestStateKey())
}
