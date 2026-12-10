package fastmcp

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestVisibleLogsTheErrorItHides(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	s := New("s", WithMaskErrorDetails(), WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))

	err := &failure{call: binding{Method: "tools/call", Name: "login"}, err: errors.New("password=hunter2")}

	got := s.visible(err, err)

	if strings.Contains(got.Error(), "hunter2") || !strings.Contains(logs.String(), "hunter2") {
		t.Fatalf("client sees %q; server logged %q", got, logs.String())
	}
}
