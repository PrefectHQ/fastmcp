package fastmcp

import (
	"bytes"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestVisibleLogsTheErrorItHides(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	s := New("s", WithMaskErrorDetails(), WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))

	err := &failure{call: binding{Method: "tools/call", Name: "login"}, err: errors.New("password=hunter2")}

	got := s.visible(err, err, true)

	if strings.Contains(got.Error(), "hunter2") || !strings.Contains(logs.String(), "hunter2") {
		t.Fatalf("client sees %q; server logged %q", got, logs.String())
	}
}

func TestErrorResponseMasksWithoutLogging(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	s := New("s", WithMaskErrorDetails(), WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	err := &failure{call: binding{Method: "tools/call", Name: "login"}, err: errors.New("password=hunter2")}

	res, rpcErr := s.ErrorResponse(&mcp.CallToolRequest{}, err)

	want := errorResult(errors.New("Error calling tool 'login'"))
	if rpcErr != nil || !reflect.DeepEqual(res, want) || logs.Len() != 0 {
		t.Fatalf("response %+v, %v; server logged %q", res, rpcErr, logs.String())
	}
}

func TestErrorNamesUsePythonQuoting(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"雪":                    "'雪'",
		"it's":                 "\"it's\"",
		"it's \"cold\"":        "'it\\'s \"cold\"'",
		"\\\n\r\t":             "'\\\\\\n\\r\\t'",
		"\x07\u200b\U000e0001": "'\\x07\\u200b\\U000e0001'",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := errorName(name); got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}
