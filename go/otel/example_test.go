package otel_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/middleware"
	"github.com/prefectlabs/fastmcp-go/otel"
)

type cityArgs struct {
	City string `json:"city"`
}

// newWeather returns a server with one tool, recorded by telemetry.
func newWeather(telemetry *otel.Telemetry) *fastmcp.Server {
	s := fastmcp.New("weather", fastmcp.WithTelemetry(telemetry))
	fastmcp.AddTool(s, "forecast", func(_ context.Context, in cityArgs) (string, error) {
		return "Sunny in " + in.City, nil
	})
	return s
}

// callForecast connects to s in memory, with opts, and calls forecast.
func callForecast(ctx context.Context, s *fastmcp.Server, opts ...client.Option) {
	c, err := client.Connect(ctx, s.InMemory(), opts...)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "forecast", cityArgs{City: "London"}); err != nil {
		log.Fatal(err)
	}
	_ = c.Close()
}

// printSpans prints each span the exporter holds, except the
// server/discover every client sends on connecting: its kind, its name,
// and the attributes named in keys.
func printSpans(exporter *tracetest.InMemoryExporter, keys ...string) {
	for _, span := range exporter.GetSpans() {
		if span.Name == "server/discover" {
			continue
		}
		line := []string{span.SpanKind.String(), fmt.Sprintf("%q", span.Name)}
		for _, kv := range span.Attributes {
			if slices.Contains(keys, string(kv.Key)) {
				line = append(line, fmt.Sprintf("%s=%s", kv.Key, kv.Value.String()))
			}
		}
		fmt.Println(strings.Join(line, " "))
	}
}

func ExampleNewTelemetry() {
	exporter := tracetest.NewInMemoryExporter()
	tracing := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))

	s := fastmcp.New("weather", fastmcp.WithTelemetry(otel.NewTelemetry(otel.WithTracerProvider(tracing))))
	fastmcp.AddTool(s, "forecast", func(_ context.Context, in cityArgs) (string, error) {
		return "Sunny in " + in.City, nil
	})

	callForecast(context.Background(), s)
	printSpans(exporter, "fastmcp.server.name", "fastmcp.component.key", "gen_ai.tool.name")
	// Output:
	// server "tools/call forecast" fastmcp.server.name=weather fastmcp.component.key=tool:forecast@ gen_ai.tool.name=forecast
}

func ExampleTelemetry() {
	exporter := tracetest.NewInMemoryExporter()
	tracing := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))

	gateway := fastmcp.New("gateway", fastmcp.WithTelemetry(otel.NewTelemetry(otel.WithTracerProvider(tracing))))
	weather := fastmcp.New("weather")
	fastmcp.AddTool(weather, "forecast", func(_ context.Context, in cityArgs) (string, error) {
		return "Sunny in " + in.City, nil
	})
	gateway.Mount(weather, fastmcp.WithNamespace("weather"))

	ctx := context.Background()
	c, err := client.Connect(ctx, gateway.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "weather_forecast", cityArgs{City: "London"}); err != nil {
		log.Fatal(err)
	}
	_ = c.Close()
	printSpans(exporter, "fastmcp.server.name")
	// Output:
	// internal "tools/call forecast" fastmcp.server.name=weather
	// internal "delegate forecast"
	// server "tools/call weather_forecast" fastmcp.server.name=gateway
}

func ExampleTelemetry_Request() {
	exporter := tracetest.NewInMemoryExporter()
	tracing := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))

	s := fastmcp.New("weather", fastmcp.WithMaskErrorDetails(),
		fastmcp.WithTelemetry(otel.NewTelemetry(otel.WithTracerProvider(tracing))))
	fastmcp.AddTool(s, "forecast", func(context.Context, cityArgs) (string, error) {
		return "", errors.New("the API key ab12cd is invalid")
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	_, err = c.CallTool(ctx, "forecast", cityArgs{City: "London"})
	fmt.Println("client:", err)
	_ = c.Close()
	for _, span := range exporter.GetSpans() {
		if span.Name == "tools/call forecast" {
			fmt.Println("span:", span.Status.Code, span.Status.Description)
		}
	}
	printSpans(exporter, "error.type")
	// Output:
	// client: Error calling tool 'forecast'
	// span: Error Error calling tool 'forecast'
	// server "tools/call forecast" error.type=tool_error
}

func ExampleTelemetry_Route() {
	exporter := tracetest.NewInMemoryExporter()
	tracing := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))

	s := fastmcp.New("weather", fastmcp.WithTelemetry(otel.NewTelemetry(otel.WithTracerProvider(tracing))))
	fastmcp.AddResource(s, "data://cities", func(context.Context) (string, error) { return "London", nil })
	fastmcp.AddTool(s, "forecast", func(ctx context.Context, _ struct{}) (string, error) {
		cities, err := fastmcp.ReadResource(ctx, "data://cities")
		if err != nil {
			return "", err
		}
		return "Sunny in " + cities.Contents[0].Text, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "forecast", nil); err != nil {
		log.Fatal(err)
	}
	_ = c.Close()
	printSpans(exporter, "fastmcp.component.key")
	// Output:
	// internal "resources/read" fastmcp.component.key=resource:data://cities@
	// server "tools/call forecast" fastmcp.component.key=tool:forecast@
}

func ExampleClientMiddleware() {
	exporter := tracetest.NewInMemoryExporter()
	tracing := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	s := newWeather(otel.NewTelemetry(otel.WithTracerProvider(tracing)))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory(),
		client.WithMiddleware(otel.ClientMiddleware(otel.WithTracerProvider(tracing))))
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "forecast", cityArgs{City: "London"}); err != nil {
		log.Fatal(err)
	}
	_ = c.Close()

	spans := exporter.GetSpans()
	clientSpan, serverSpan := spans[len(spans)-1], spans[len(spans)-2]
	fmt.Println(clientSpan.SpanKind, clientSpan.Name)
	fmt.Println(serverSpan.SpanKind, serverSpan.Name)
	fmt.Println("same trace:", serverSpan.SpanContext.TraceID() == clientSpan.SpanContext.TraceID())
	fmt.Println("server's parent is the client:", serverSpan.Parent.SpanID() == clientSpan.SpanContext.SpanID())
	// Output:
	// client tools/call forecast
	// server tools/call forecast
	// same trace: true
	// server's parent is the client: true
}

// countSpans calls forecast on a server whose telemetry has mode, with a
// client that records too, and prints how many spans each side recorded.
func countSpans(mode otel.Mode) {
	exporter := tracetest.NewInMemoryExporter()
	tracing := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	s := newWeather(otel.NewTelemetry(otel.WithTracerProvider(tracing), otel.WithMode(mode)))

	callForecast(context.Background(), s, client.WithMiddleware(otel.ClientMiddleware(otel.WithTracerProvider(tracing), otel.WithMode(mode))))
	fmt.Printf("%s: %d spans\n", mode, len(exporter.GetSpans()))
}

func ExampleMode() {
	for _, mode := range []otel.Mode{otel.ModeNative, otel.ModePropagationOnly, otel.ModeOff} {
		countSpans(mode)
	}
	// Output:
	// native: 3 spans
	// propagation_only: 0 spans
	// off: 0 spans
}

func ExampleModeNative() {
	countSpans(otel.ModeNative)
	// Output: native: 3 spans
}

func ExampleModePropagationOnly() {
	exporter := tracetest.NewInMemoryExporter()
	tracing := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	s := fastmcp.New("weather", fastmcp.WithTelemetry(otel.NewTelemetry(
		otel.WithTracerProvider(tracing), otel.WithMode(otel.ModePropagationOnly))))
	fastmcp.AddTool(s, "forecast", func(ctx context.Context, in cityArgs) (string, error) {
		// The handler's own span continues the caller's trace.
		_, span := tracing.Tracer("weather-api").Start(ctx, "fetch forecast")
		defer span.End()
		return "Sunny in " + in.City, nil
	})

	ctx, caller := tracing.Tracer("app").Start(context.Background(), "plan trip")
	callForecast(ctx, s, client.WithMiddleware(otel.ClientMiddleware(otel.WithMode(otel.ModePropagationOnly))))
	caller.End()

	for _, span := range exporter.GetSpans() {
		fmt.Println(span.Name, "in the caller's trace:", span.SpanContext.TraceID() == caller.SpanContext().TraceID())
	}
	// Output:
	// fetch forecast in the caller's trace: true
	// plan trip in the caller's trace: true
}

func ExampleModeOff() {
	countSpans(otel.ModeOff)
	// Output: off: 0 spans
}

func ExampleModeEnv() {
	fmt.Println(otel.ModeEnv)
	// Output: FASTMCP_TELEMETRY_MODE
}

func ExampleScopeName() {
	exporter := tracetest.NewInMemoryExporter()
	tracing := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	callForecast(context.Background(), newWeather(otel.NewTelemetry(otel.WithTracerProvider(tracing))))
	fmt.Println(exporter.GetSpans()[0].InstrumentationScope.Name == otel.ScopeName, otel.ScopeName)
	// Output: true fastmcp
}

func ExampleSuppress() {
	exporter := tracetest.NewInMemoryExporter()
	tracing := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	s := fastmcp.New("weather", fastmcp.WithTelemetry(otel.NewTelemetry(otel.WithTracerProvider(tracing))))
	fastmcp.AddResource(s, "data://cities", func(context.Context) (string, error) { return "London", nil })
	fastmcp.AddTool(s, "forecast", func(ctx context.Context, _ struct{}) (string, error) {
		// This read is the tool's own business, so it gets no span.
		cities, err := fastmcp.ReadResource(otel.Suppress(ctx), "data://cities")
		if err != nil {
			return "", err
		}
		return "Sunny in " + cities.Contents[0].Text, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "forecast", nil); err != nil {
		log.Fatal(err)
	}
	_ = c.Close()
	printSpans(exporter)
	// Output:
	// server "tools/call forecast"
}

func ExampleOption() {
	exporter := tracetest.NewInMemoryExporter()
	tracing := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	opts := []otel.Option{otel.WithTracerProvider(tracing), otel.WithMode(otel.ModeNative)}

	callForecast(context.Background(), newWeather(otel.NewTelemetry(opts...)),
		client.WithMiddleware(otel.ClientMiddleware(opts...)))
	printSpans(exporter)
	// Output:
	// server "tools/call forecast"
	// client "tools/call forecast"
}

func ExampleWithTracerProvider() {
	exporter := tracetest.NewInMemoryExporter()
	tracing := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))

	callForecast(context.Background(), newWeather(otel.NewTelemetry(otel.WithTracerProvider(tracing))))
	printSpans(exporter)
	// Output:
	// server "tools/call forecast"
}

func ExampleWithMode() {
	countSpans(otel.ModePropagationOnly)
	// Output: propagation_only: 0 spans
}

// printUsage prints each data point of the usage histogram: its count and
// the attributes named in keys.
func printUsage(reader sdkmetric.Reader, keys ...string) {
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		log.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			histogram, ok := m.Data.(metricdata.Histogram[float64])
			if !ok {
				continue
			}
			for _, point := range histogram.DataPoints {
				line := []string{m.Name, m.Unit, strconv.FormatUint(point.Count, 10)}
				for _, key := range keys {
					if v, ok := point.Attributes.Value(attribute.Key(key)); ok {
						line = append(line, key+"="+v.String())
					}
				}
				fmt.Println(strings.Join(line, " "))
			}
		}
	}
}

func ExampleNewUsageRecorder() {
	reader := sdkmetric.NewManualReader()
	metrics := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))

	recorder, err := otel.NewUsageRecorder(otel.WithMeterProvider(metrics))
	if err != nil {
		log.Fatal(err)
	}
	s := fastmcp.New("weather", fastmcp.WithMiddleware(middleware.NewUsageMiddleware(middleware.UsageOptions{
		Recorder: recorder,
		UserID:   middleware.UserIDOmit,
	})))
	fastmcp.AddTool(s, "forecast", func(_ context.Context, in cityArgs) (string, error) {
		return "Sunny in " + in.City, nil
	})

	callForecast(context.Background(), s)
	printUsage(reader, "mcp.method.name", "gen_ai.tool.name")
	// Output:
	// mcp.server.operation.duration s 1 mcp.method.name=tools/call gen_ai.tool.name=forecast
}

func ExampleUsageRecorder() {
	reader := sdkmetric.NewManualReader()
	recorder, err := otel.NewUsageRecorder(otel.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))))
	if err != nil {
		log.Fatal(err)
	}
	s := fastmcp.New("weather", fastmcp.WithMiddleware(middleware.NewUsageMiddleware(middleware.UsageOptions{
		Recorder: recorder,
		UserID:   middleware.UserIDOmit,
	})))
	fastmcp.AddTool(s, "forecast", func(context.Context, cityArgs) (string, error) {
		return "", errors.New("no forecast today")
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	_, _ = c.CallTool(ctx, "forecast", cityArgs{City: "London"})
	_, _ = c.CallTool(ctx, "forecast", cityArgs{City: "Paris"})
	_ = c.Close()
	printUsage(reader, "gen_ai.tool.name", "error.type")
	// Output:
	// mcp.server.operation.duration s 2 gen_ai.tool.name=forecast error.type=tool_error
}

func ExampleUsageRecorder_RecordUsage() {
	reader := sdkmetric.NewManualReader()
	recorder, err := otel.NewUsageRecorder(otel.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))))
	if err != nil {
		log.Fatal(err)
	}

	recorder.RecordUsage(context.Background(), middleware.Usage{Method: "prompts/get", Name: "summary", StatusCode: "-32602"})
	printUsage(reader, "mcp.method.name", "gen_ai.prompt.name", "rpc.status_code")
	// Output:
	// mcp.server.operation.duration s 1 mcp.method.name=prompts/get gen_ai.prompt.name=summary rpc.status_code=-32602
}

func ExampleWithMeterProvider() {
	reader := sdkmetric.NewManualReader()
	recorder, err := otel.NewUsageRecorder(otel.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))))
	if err != nil {
		log.Fatal(err)
	}
	recorder.RecordUsage(context.Background(), middleware.Usage{Method: "tools/call", Name: "forecast"})
	printUsage(reader, "gen_ai.tool.name")
	// Output:
	// mcp.server.operation.duration s 1 gen_ai.tool.name=forecast
}
