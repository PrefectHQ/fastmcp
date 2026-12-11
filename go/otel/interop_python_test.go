//go:build interop

// The interop tests run Python FastMCP with `uv run --script`, which needs
// uv and network access, so they are behind the interop build tag; `make
// interop` runs them.
package otel_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/otel"
)

// serveEnv makes the test binary serve the test components on stdio,
// writing its spans to the file the variable names, instead of running
// tests, so the Python client can start it.
const serveEnv = "FASTMCP_INTEROP_SERVE_OTEL"

const script = "testdata/otel_python.py"

func init() {
	path := os.Getenv(serveEnv)
	if path == "" {
		return
	}
	tracing := sdktrace.NewTracerProvider(sdktrace.WithSyncer(jsonLines(path)))
	s := fastmcp.New("test-server", fastmcp.WithTelemetry(otel.NewTelemetry(otel.WithTracerProvider(tracing))))
	stock(s)
	mountPeers(s)
	if err := s.Run(context.Background()); err != nil {
		log.Fatal(err)
	}
	os.Exit(0)
}

// mountPeers mounts on s the servers otel_python.py mounts: childServer in
// the namespace child, and a server that masks error details, whose tool
// fails with a secret, in the namespace vault.
func mountPeers(s *fastmcp.Server) {
	s.Mount(childServer(), fastmcp.WithNamespace("child"))
	vault := fastmcp.New("vault", fastmcp.WithMaskErrorDetails())
	fastmcp.AddTool(vault, "unlock", func(context.Context, struct{}) (string, error) {
		return "", errors.New("password=hunter2")
	})
	s.Mount(vault, fastmcp.WithNamespace("vault"))
}

// A recordedSpan is a span as otel_python.py's describe writes it.
type recordedSpan struct {
	Name         string           `json:"name"`
	Kind         string           `json:"kind"`
	Scope        string           `json:"scope"`
	Attributes   map[string]any   `json:"attributes"`
	Status       string           `json:"status"`
	Description  string           `json:"description"`
	Events       []recordedEvent  `json:"events"`
	Links        []map[string]any `json:"links"`
	TraceID      string           `json:"trace_id"`
	SpanID       string           `json:"span_id"`
	ParentSpanID string           `json:"parent_span_id"`
}

// A recordedEvent is a span event as otel_python.py's describe writes it.
type recordedEvent struct {
	Name       string         `json:"name"`
	Attributes map[string]any `json:"attributes"`
}

func describe(s tracetest.SpanStub) recordedSpan {
	r := recordedSpan{
		Name:        s.Name,
		Kind:        s.SpanKind.String(),
		Scope:       s.InstrumentationScope.Name,
		Attributes:  attrs(s.Attributes),
		Status:      strings.ToLower(s.Status.Code.String()),
		Description: s.Status.Description,
		TraceID:     s.SpanContext.TraceID().String(),
		SpanID:      s.SpanContext.SpanID().String(),
	}
	if s.Parent.IsValid() {
		r.ParentSpanID = s.Parent.SpanID().String()
	}
	for _, e := range s.Events {
		r.Events = append(r.Events, recordedEvent{Name: e.Name, Attributes: attrs(e.Attributes)})
	}
	for _, l := range s.Links {
		r.Links = append(r.Links, attrs(l.Attributes))
	}
	return r
}

// jsonLines is a span exporter that appends each span to a file, one JSON
// object per line, as otel_python.py's exporter does.
type jsonLines string

func (path jsonLines) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	var lines []byte
	for _, s := range tracetest.SpanStubsFromReadOnlySpans(spans) {
		line, err := json.Marshal(describe(s))
		if err != nil {
			return err
		}
		lines = append(append(lines, line...), '\n')
	}
	f, err := os.OpenFile(string(path), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(lines)
	return errors.Join(err, f.Close())
}

func (jsonLines) Shutdown(context.Context) error { return nil }

func readSpans(t *testing.T, path string) []recordedSpan {
	t.Helper()
	// G304: path is a file in the test's temporary directory.
	data, err := os.ReadFile(path) //nolint:gosec // see above
	if err != nil {
		t.Fatal(err)
	}
	var spans []recordedSpan
	for line := range bytes.Lines(data) {
		var s recordedSpan
		if err := json.Unmarshal(line, &s); err != nil {
			t.Fatal(err)
		}
		spans = append(spans, s)
	}
	return spans
}

func timeout(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// sendRequests sends the requests otel_python.py's client sends.
func sendRequests(ctx context.Context, t *testing.T, c *client.Client) {
	t.Helper()
	steps := []func() error{
		func() error { _, err := c.CallTool(ctx, "greet", nameArgs{Name: "World"}); return err },
		func() error { _, err := c.ReadResource(ctx, "config://app"); return err },
		func() error { _, err := c.ReadResource(ctx, "users://123/profile"); return err },
		func() error { _, err := c.GetPrompt(ctx, "greeting", map[string]string{"name": "World"}); return err },
		func() error { _, err := c.ListTools(ctx); return err },
		func() error { _, err := c.CallTool(ctx, "child_child_tool", nil); return err },
	}
	for _, step := range steps {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = c.CallTool(ctx, "failing_tool", nil)
	_, _ = c.CallTool(ctx, "vault_unlock", nil)
	_, _ = c.ReadResource(ctx, "missing://x")
}

// departures are the attributes the ports set differently, each
// documented in docs/telemetry.md: Python makes up an mcp.session.id for
// each 2026-07-28 request, and Go sets none.
var departures = []string{"mcp.session.id"}

// eventDepartures are the exception event's attributes the ports set
// differently, each documented in docs/telemetry.md: Python names the
// exception's class and adds its stack trace and whether it escaped; Go
// errors have no class and the event has no stack trace.
var eventDepartures = []string{"exception.type", "exception.stacktrace", "exception.escaped"}

// rootMessages maps the text a Go server sends a client for each failure
// of the test requests to the text Python FastMCP 4.2.8 sends. Both ports'
// spans record the text their client receives, so the texts differ only
// as the root package's messages do: Python prefixes an unmasked tool
// error with "Error calling tool 'name': ", names the URI of a missing
// resource, and names a masked mounted tool by its own name, where Go
// names it as the client called it.
var rootMessages = map[string]string{
	"Something went wrong":              "Error calling tool 'failing_tool': Something went wrong",
	"Resource not found":                "Resource not found: 'missing://x'",
	"Error calling tool 'vault_unlock'": "Error calling tool 'unlock'",
}

// asPython returns Go server spans with rootMessages applied to their
// status descriptions and exception messages.
func asPython(spans []recordedSpan) []recordedSpan {
	out := make([]recordedSpan, 0, len(spans))
	for _, s := range spans {
		if text, ok := rootMessages[s.Description]; ok && s.Kind == "server" {
			s.Description = text
			events := make([]recordedEvent, 0, len(s.Events))
			for _, e := range s.Events {
				e.Attributes = maps.Clone(e.Attributes)
				e.Attributes["exception.message"] = text
				events = append(events, e)
			}
			s.Events = events
		}
		out = append(out, s)
	}
	return out
}

// searchSpan is the INTERNAL span Python records when a read of a URI
// that no resource serves lists a mounted server's templates to search
// them, which docs/telemetry.md lists as a departure: Go records no span
// for that search.
const searchSpan = "resources/templates/list"

// comparableSpans returns the fastmcp spans of kind, without searchSpan,
// each as JSON: its name, status and description, events and links with
// their attributes, attributes without the departures, and the name and
// kind of its nearest fastmcp ancestor, or "remote" for a parent in
// another process. The JSON-RPC request ID depends on what the client
// sent before, so only its type is kept.
func comparableSpans(spans []recordedSpan, kind string) []string {
	byID := map[string]recordedSpan{}
	for _, s := range spans {
		byID[s.SpanID] = s
	}
	var out []string
	for _, s := range spans {
		if s.Scope != "fastmcp" || s.Kind != kind || s.Kind == "internal" && s.Name == searchSpan {
			continue
		}
		a := maps.Clone(s.Attributes)
		for _, key := range departures {
			delete(a, key)
		}
		if id, ok := a["jsonrpc.request.id"]; ok {
			a["jsonrpc.request.id"] = fmt.Sprintf("%T", id)
		}
		events := []recordedEvent{}
		for _, e := range s.Events {
			e.Attributes = maps.Clone(e.Attributes)
			for _, key := range eventDepartures {
				delete(e.Attributes, key)
			}
			events = append(events, e)
		}
		line, _ := json.Marshal(map[string]any{
			"name": s.Name, "status": s.Status, "description": s.Description,
			"events": events, "links": append([]map[string]any{}, s.Links...), "attributes": a,
			"parent": ancestor(byID, s),
		})
		out = append(out, string(line))
	}
	slices.Sort(out)
	return out
}

// ancestor returns the name and kind of the nearest fastmcp span above s,
// "remote" when s's parent is not among the spans, or "" when s has none.
func ancestor(byID map[string]recordedSpan, s recordedSpan) string {
	if s.ParentSpanID == "" {
		return ""
	}
	for p, ok := byID[s.ParentSpanID]; ok; p, ok = byID[p.ParentSpanID] {
		if p.Scope == "fastmcp" {
			return p.Kind + " " + p.Name
		}
		if p.ParentSpanID == "" {
			return ""
		}
	}
	return "remote"
}

func TestGoAndPythonServersRecordTheSameSpans(t *testing.T) {
	t.Parallel()
	ctx := timeout(t)
	pythonSpans := filepath.Join(t.TempDir(), "python.jsonl")
	py, err := client.Connect(ctx, client.Command("uv", "run", "--quiet", "--script", script, "serve", pythonSpans))
	if err != nil {
		t.Fatal(err)
	}
	sendRequests(ctx, t, py)
	if err := py.Close(); err != nil {
		t.Fatal(err)
	}
	r := newRecorder()
	var stdio fastmcptest.Transport
	for _, tr := range fastmcptest.Transports() {
		if tr.Name == "stdio" {
			stdio = tr
		}
	}
	s := newServer(r)
	mountPeers(s)
	sendRequests(ctx, t, stdio.Connect(t, s))

	var goSpans []recordedSpan
	for _, s := range r.spans() {
		goSpans = append(goSpans, describe(s))
	}
	python := readSpans(t, pythonSpans)
	goSpans = asPython(goSpans)
	got := append(comparableSpans(goSpans, "server"), comparableSpans(goSpans, "internal")...)
	want := append(comparableSpans(python, "server"), comparableSpans(python, "internal")...)

	if !slices.Equal(got, want) {
		t.Errorf("Go server spans:\n%s\nPython server spans:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestPythonClientSpansMatchAndParentTheGoServersSpans(t *testing.T) {
	t.Parallel()
	ctx := timeout(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pythonSpans, goServerSpans := filepath.Join(dir, "python.jsonl"), filepath.Join(dir, "go.jsonl")
	// G204: every argument is a constant of this test, a path in its
	// temporary directory, or the path of its own binary.
	cmd := exec.CommandContext(ctx, "uv", "run", "--quiet", "--script", script, "client", pythonSpans, self) //nolint:gosec // see above
	cmd.Env = append(os.Environ(), "FASTMCP_INTEROP_OTEL_SPANS="+goServerSpans)
	cmd.Stderr = t.Output()
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	r := newRecorder()
	s := newServer(r)
	mountPeers(s)
	sendRequests(ctx, t, fastmcptest.Connect(t, s, client.WithMiddleware(otel.ClientMiddleware(r.options(otel.ModeNative)...))))

	var goSpans []recordedSpan
	for _, s := range r.spans() {
		goSpans = append(goSpans, describe(s))
	}
	python := readSpans(t, pythonSpans)
	if got, want := comparableSpans(goSpans, "client"), comparableSpans(python, "client"); !slices.Equal(got, want) {
		t.Errorf("Go client spans:\n%s\nPython client spans:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Python's MCP SDK records a CLIENT span of its own, "MCP send" and
	// the method, under FastMCP's, and sends that span's context, so the
	// Go server's parent is FastMCP's span or a span under it.
	byID := map[string]recordedSpan{}
	for _, s := range python {
		byID[s.SpanID] = s
	}
	callerOf := func(id string) (recordedSpan, bool) {
		for s, ok := byID[id]; ok; s, ok = byID[s.ParentSpanID] {
			if s.Scope == "fastmcp" && s.Kind == "client" {
				return s, true
			}
		}
		return recordedSpan{}, false
	}
	// Python's client sends no trace context with server/discover and the
	// lists, so only the other spans have a parent in its trace.
	for _, s := range readSpans(t, goServerSpans) {
		if s.Kind != "server" || s.Name == "server/discover" || s.Name == "tools/list" {
			continue
		}
		caller, ok := callerOf(s.ParentSpanID)
		if !ok || caller.TraceID != s.TraceID || caller.Name != s.Name {
			t.Errorf("Go server span %q has parent %s in trace %s, want the Python client's span of the same name", s.Name, s.ParentSpanID, s.TraceID)
		}
	}
}
