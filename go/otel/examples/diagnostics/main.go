// Command diagnostics traces successful and failing components to stderr.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/otel"
)

type spanLog struct{}

func (spanLog) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	for _, span := range spans {
		log.Printf("trace=%s operation=%q status=%s", span.SpanContext().TraceID(), span.Name(), span.Status().Code)
	}
	return nil
}
func (spanLog) Shutdown(context.Context) error { return nil }

type (
	echoArgs struct {
		Message string `json:"message"`
	}
	errorArgs struct {
		Code string `json:"code"`
	}
	greetArgs struct {
		Name string `json:"name,omitempty" default:"World"`
	}
	failArgs struct {
		Message string `json:"message,omitempty" default:"Intentional tool failure"`
	}
)

func newServer() *fastmcp.Server {
	tracing := sdktrace.NewTracerProvider(sdktrace.WithSyncer(spanLog{}))
	return diagnostics(tracing)
}

func diagnostics(tracing *sdktrace.TracerProvider) *fastmcp.Server {
	telemetry := otel.NewTelemetry(otel.WithTracerProvider(tracing), otel.WithMode(otel.ModeNative))
	s := fastmcp.New("Diagnostics Server", fastmcp.WithTelemetry(telemetry))
	fastmcp.AddTool(s, "ping", func(context.Context, struct{}) (string, error) { return "pong", nil })
	fastmcp.AddResource(s, "diag://status", func(context.Context) (string, error) { return "OK", nil })
	fastmcp.AddResourceTemplate(s, "diag://echo/{message}", func(_ context.Context, in echoArgs) (string, error) { return "Echo: " + in.Message, nil })
	fastmcp.AddPrompt(s, "greet", func(_ context.Context, in greetArgs) (string, error) { return "Hello, " + in.Name + "!", nil })

	fastmcp.AddTool(s, "fail_tool", func(_ context.Context, in failArgs) (string, error) { return "", fastmcp.Errorf("%s", in.Message) })
	fastmcp.AddResource(s, "diag://error", func(context.Context) (string, error) { return "", errors.New("intentional resource failure") })
	fastmcp.AddResourceTemplate(s, "diag://error/{code}", func(_ context.Context, in errorArgs) (string, error) {
		return "", fmt.Errorf("intentional template failure: %s", in.Code)
	})
	fastmcp.AddPrompt(s, "fail", func(context.Context, struct{}) (string, error) { return "", errors.New("intentional prompt failure") })
	return s
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newServer().Run(ctx)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
