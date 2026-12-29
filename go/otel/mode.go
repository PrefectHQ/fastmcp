package otel

import (
	"context"
	"fmt"
	"os"
)

// A Mode says what the package does with traces, as Python FastMCP's
// telemetry_mode setting does.
type Mode string

const (
	// ModeNative records spans and propagates trace context. It is the
	// default.
	ModeNative Mode = "native"
	// ModePropagationOnly records no spans, but still sends the trace
	// context in each request's _meta and continues the trace a request's
	// _meta carries, so the spans a handler records join the caller's
	// trace. Use it when other instrumentation records the MCP spans.
	ModePropagationOnly Mode = "propagation_only"
	// ModeOff records no spans and leaves the trace context alone: nothing
	// is read from _meta or written to it.
	ModeOff Mode = "off"
)

// ModeEnv is the environment variable that sets the default [Mode], as it
// does for Python FastMCP. [NewTelemetry] and [ClientMiddleware] read it
// when no [WithMode] option is given, and panic when it holds anything
// but a mode, as an invalid value fails Python FastMCP's settings.
const ModeEnv = "FASTMCP_TELEMETRY_MODE"

// modeFromEnv returns the mode getenv's ModeEnv names, or ModeNative when
// it is unset or empty.
func modeFromEnv(getenv func(string) string) (Mode, error) {
	value := getenv(ModeEnv)
	if value == "" {
		return ModeNative, nil
	}
	m := Mode(value)
	if !m.valid() {
		return "", fmt.Errorf("otel: %s is %q, not native, propagation_only, or off", ModeEnv, value)
	}
	return m, nil
}

func (m Mode) valid() bool {
	return m == ModeNative || m == ModePropagationOnly || m == ModeOff
}

type suppressKey struct{}

// Suppress returns ctx with this package's spans turned off for the work
// done with it, while trace context still propagates, as Python FastMCP's
// suppress_fastmcp_telemetry does: [ModeNative] acts as
// [ModePropagationOnly] for ctx. Spans of other instrumentation are
// recorded as usual. It has no effect under [ModeOff].
func Suppress(ctx context.Context) context.Context {
	return context.WithValue(ctx, suppressKey{}, true)
}

// effective returns the mode that applies to work done with ctx.
func (m Mode) effective(ctx context.Context) Mode {
	if m == ModeNative && ctx.Value(suppressKey{}) != nil {
		return ModePropagationOnly
	}
	return m
}

// defaultMode is the mode a constructor uses without WithMode. It panics
// when the environment names no mode, as an invalid setting fails Python
// FastMCP's settings.
func defaultMode() Mode {
	m, err := modeFromEnv(os.Getenv)
	if err != nil {
		panic(err)
	}
	return m
}
