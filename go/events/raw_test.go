package events_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// A wire is a raw in-memory connection to a server, for tests that read
// every message the server sends, such as each frame of a stream.
type wire struct {
	t    fatalReporter
	conn mcp.Connection
}

// fatalReporter is the part of testing.TB a wire uses, so an Example, which has
// no testing.TB, can use one too.
type fatalReporter interface {
	Helper()
	Fatal(args ...any)
	Fatalf(format string, args ...any)
	Cleanup(func())
}

var _ fatalReporter = testing.TB(nil)

// dial connects a wire to s, and closes it when the test ends.
func dial(t fatalReporter, s *fastmcp.Server) *wire {
	t.Helper()
	conn, err := s.InMemory().Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &wire{t, conn}
}

// write writes msg.
func (w *wire) write(msg jsonrpc.Message) {
	w.t.Helper()
	if err := w.conn.Write(context.Background(), msg); err != nil {
		w.t.Fatal(err)
	}
}

// requestMeta is the _meta every 2026-07-28 request carries.
var requestMeta = map[string]any{
	"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
	"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "t", "version": "0"},
	"io.modelcontextprotocol/clientCapabilities": map[string]any{},
}

// send writes request 1 with method and params, which gets the standard
// _meta added.
func (w *wire) send(method string, params map[string]any) {
	w.t.Helper()
	params = maps.Clone(params)
	if params == nil {
		params = map[string]any{}
	}
	params["_meta"] = requestMeta
	raw, err := json.Marshal(params)
	if err != nil {
		w.t.Fatal(err)
	}
	rid, err := jsonrpc.MakeID(float64(1))
	if err != nil {
		w.t.Fatal(err)
	}
	w.write(&jsonrpc.Request{ID: rid, Method: method, Params: raw})
}

// cancel writes notifications/cancelled for request 1.
func (w *wire) cancel() {
	w.t.Helper()
	raw, _ := json.Marshal(map[string]any{"requestId": 1})
	w.write(&jsonrpc.Request{Method: "notifications/cancelled", Params: raw})
}

// A message is one message the server sent: a notification, or the
// response to a request.
type message struct {
	method string
	params map[string]any
	result map[string]any
	err    *jsonrpc.Error
}

// read returns the next message the server sends.
func (w *wire) read() message {
	w.t.Helper()
	msg, err := w.conn.Read(context.Background())
	if err != nil {
		w.t.Fatalf("reading: %v", err)
	}
	switch m := msg.(type) {
	case *jsonrpc.Request:
		var params map[string]any
		_ = json.Unmarshal(m.Params, &params)
		return message{method: m.Method, params: params}
	case *jsonrpc.Response:
		var result map[string]any
		_ = json.Unmarshal(m.Result, &result)
		var rpcErr *jsonrpc.Error
		_ = errors.As(m.Error, &rpcErr)
		return message{result: result, err: rpcErr}
	}
	w.t.Fatalf("unexpected message %T", msg)
	return message{}
}

// call sends a request and returns its response.
func (w *wire) call(method string, params map[string]any) message {
	w.t.Helper()
	w.send(method, params)
	return w.read()
}

// as returns v as a T, and fails the test when it is not one.
func as[T any](t fatalReporter, v any) T {
	t.Helper()
	got, ok := v.(T)
	if !ok {
		t.Fatalf("%v is a %T, not a %T", v, v, got)
	}
	return got
}
