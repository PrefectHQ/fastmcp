package fastmcp

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestVisibleLogsTheErrorItHides(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	s := New("s", WithMaskErrorDetails(), WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))

	r := newRequest(t, s, &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}})

	got := r.visible(errors.New("password=hunter2"))

	if strings.Contains(got.Error(), "hunter2") || !strings.Contains(logs.String(), "hunter2") {
		t.Fatalf("client sees %q; server logged %q", got, logs.String())
	}
}
