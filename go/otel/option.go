package otel

import (
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// ScopeName is the instrumentation scope of every span and metric this
// package records, Python FastMCP's INSTRUMENTATION_NAME. The scope has no
// version, as Python's has none.
const ScopeName = "fastmcp"

// An Option configures [NewTelemetry], [ClientMiddleware], and
// [NewUsageRecorder].
type Option func(*config)

type config struct {
	tracers trace.TracerProvider
	meters  metric.MeterProvider
	mode    Mode
}

// WithTracerProvider records spans with tp. The default is the global
// provider, otel.GetTracerProvider, which follows a later
// otel.SetTracerProvider.
func WithTracerProvider(tp trace.TracerProvider) Option {
	return func(c *config) { c.tracers = tp }
}

// WithMeterProvider records the usage metric with mp. The default is the
// global provider, otel.GetMeterProvider.
func WithMeterProvider(mp metric.MeterProvider) Option {
	return func(c *config) { c.meters = mp }
}

// WithMode sets the [Mode]. The default is the one [ModeEnv] names, or
// [ModeNative]. It panics when m is not one of the modes.
func WithMode(m Mode) Option {
	if !m.valid() {
		panic("otel: WithMode: " + string(m) + " is not native, propagation_only, or off")
	}
	return func(c *config) { c.mode = m }
}

// newConfig applies opts to the defaults. The mode is left for
// tracingMode, so that NewUsageRecorder, which has no mode, never reads
// the environment.
func newConfig(opts []Option) config {
	var c config
	for _, o := range opts {
		o(&c)
	}
	if c.tracers == nil {
		c.tracers = otel.GetTracerProvider()
	}
	if c.meters == nil {
		c.meters = otel.GetMeterProvider()
	}
	return c
}

// tracingMode returns the mode the options set, or else the one the
// environment names. The environment is read only when no option sets
// the mode, so an invalid FASTMCP_TELEMETRY_MODE does not fail a program
// that sets one.
func (c config) tracingMode() Mode {
	if c.mode == "" {
		return defaultMode()
	}
	return c.mode
}

func (c config) tracer() trace.Tracer { return c.tracers.Tracer(ScopeName) }
