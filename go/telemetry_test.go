package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// recordingTelemetry writes each request and route it sees to a journal,
// with the server's name, the error the chain or the routing returned,
// and, for a request, what the client receives for it.
type recordingTelemetry struct{ journal *journal }

func (t recordingTelemetry) Request(ctx context.Context, s *fastmcp.Server, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	res, err := next(ctx, method, req)
	sent := "nothing"
	if err != nil {
		response, shown := s.ErrorResponse(req, err)
		sent = fmt.Sprint(shown)
		if r, ok := response.(*mcp.CallToolResult); ok {
			text, _ := r.Content[0].(*mcp.TextContent)
			sent = "a tool error: " + text.Text
		}
	}
	t.journal.add(fmt.Sprintf("request %s %s err=%v sent=%s", s.Name(), method, err, sent))
	return res, err
}

func (t recordingTelemetry) Route(ctx context.Context, s *fastmcp.Server, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	res, err := next(ctx, method, req)
	t.journal.add(fmt.Sprintf("route %s %s err=%v", s.Name(), method, err))
	return res, err
}

// callTraced calls the named tool on s through an in-memory client and
// returns the journal entries for tools/call, leaving out the
// server/discover every client sends on connecting.
func callTraced(t *testing.T, s *fastmcp.Server, j *journal, tool string) []string {
	t.Helper()
	ctx := t.Context()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.CallToolRaw(ctx, tool, nil); err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(j.list(), func(e string) bool { return !strings.Contains(e, "tools/call") })
}

func diskFullServer(name string, opts ...fastmcp.ServerOption) *fastmcp.Server {
	s := fastmcp.New(name, opts...)
	fastmcp.AddTool(s, "fail", func(context.Context, struct{}) (string, error) {
		return "", errors.New("the disk is full")
	})
	return s
}

func TestTelemetrySeesTheRawErrorAndWhatTheClientReceives(t *testing.T) {
	t.Parallel()
	j := &journal{}
	s := diskFullServer("traced", fastmcp.WithTelemetry(recordingTelemetry{j}), fastmcp.WithMaskErrorDetails())

	got := callTraced(t, s, j, "fail")

	want := []string{
		"route traced tools/call err=the disk is full",
		"request traced tools/call err=the disk is full sent=a tool error: Error calling tool 'fail'",
	}
	if !slices.Equal(got, want) {
		t.Errorf("journal = %q, want %q", got, want)
	}
}

func TestTelemetryRoutesAMountedServerWithTheParentsTelemetry(t *testing.T) {
	t.Parallel()
	j := &journal{}
	parent := fastmcp.New("parent", fastmcp.WithTelemetry(recordingTelemetry{j}))
	parent.Mount(diskFullServer("child"))

	got := callTraced(t, parent, j, "fail")

	want := []string{
		"route child tools/call err=the disk is full",
		"route parent tools/call err=the disk is full",
		"request parent tools/call err=the disk is full sent=a tool error: Error calling tool 'fail': the disk is full",
	}
	if !slices.Equal(got, want) {
		t.Errorf("journal = %q, want %q", got, want)
	}
}

func TestTelemetryOfAMountedServerRoutesWithoutTheParents(t *testing.T) {
	t.Parallel()
	j := &journal{}
	parent := fastmcp.New("parent")
	parent.Mount(diskFullServer("child", fastmcp.WithTelemetry(recordingTelemetry{j})))

	got := callTraced(t, parent, j, "fail")

	want := []string{"route child tools/call err=the disk is full"}
	if !slices.Equal(got, want) {
		t.Errorf("journal = %q, want %q", got, want)
	}
}

func TestWithTelemetryPanicsOnNil(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("WithTelemetry(nil) did not panic")
		}
	}()
	fastmcp.WithTelemetry(nil)
}
