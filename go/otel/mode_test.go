package otel_test

import (
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/otel"
)

func TestWithModePanicsOnAnUnknownMode(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("WithMode(loud) did not panic")
		}
	}()
	otel.WithMode("loud")
}

func TestTheEnvironmentSetsTheDefaultMode(t *testing.T) {
	t.Setenv(otel.ModeEnv, "off")
	r := newRecorder()
	s := fastmcp.New("test-server", fastmcp.WithTelemetry(otel.NewTelemetry(otel.WithTracerProvider(r.provider))))
	stock(s)
	c := fastmcptest.Connect(t, s)
	if _, err := c.CallTool(t.Context(), "greet", nameArgs{Name: "x"}); err != nil {
		t.Fatal(err)
	}

	if got := names(r.spans()); len(got) != 0 {
		t.Errorf("spans = %q, want none", got)
	}
}

func TestAnInvalidModeInTheEnvironmentPanics(t *testing.T) {
	t.Setenv(otel.ModeEnv, "loud")
	defer func() {
		if recover() == nil {
			t.Error("NewTelemetry did not panic")
		}
	}()
	otel.NewTelemetry()
}
