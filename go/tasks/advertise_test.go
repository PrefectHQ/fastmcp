package tasks_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/tasks"
)

// listingServer returns a started server with tools of every kind a list
// shows: one whose argument binds an Mcp-Param header, one with tags and
// _meta, a mounted server's tools, and a provider's tools, two to a page.
// Its tasks extension is ext, or none when ext is nil.
func listingServer(t *testing.T, ext *tasks.Extension) *fastmcp.Server {
	t.Helper()
	opts := []fastmcp.ServerOption{
		fastmcp.WithLogger(slog.New(slog.DiscardHandler)), fastmcp.WithPageSize(2),
		fastmcp.WithStateKey([]byte(strings.Repeat("k", 32))),
	}
	if ext != nil {
		opts = append(opts, fastmcp.WithExtension(ext))
	}
	s := fastmcp.New("parent", opts...)
	addDeploy(s)
	fastmcp.AddTool(s, "tagged", func(context.Context, struct{}) (string, error) { return "", nil },
		fastmcp.Tags("ops"), fastmcp.Meta(map[string]any{"owner": "infra"}))
	child := fastmcp.New("child", fastmcp.WithLogger(slog.New(slog.DiscardHandler)),
		fastmcp.WithExtension(tasks.New(tasks.Tool("sum", tasks.Required))))
	addSum(child)
	s.Mount(child, fastmcp.WithNamespace("c"))
	s.AddProvider(remote{})
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	return s
}

func rpcRequest(t *testing.T, url, method string, params map[string]any) *http.Request {
	t.Helper()
	params["_meta"] = map[string]any{
		"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "t", "version": "0"},
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", method)
	return req
}

// rpc posts one JSON-RPC request and returns the result it answers with.
func rpc(t *testing.T, url, method string, params map[string]any) map[string]any {
	t.Helper()
	resp, err := http.DefaultClient.Do(rpcRequest(t, url, method, params))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return rpcResult(t, raw)
}

func rpcResult(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	// The answer comes as one server-sent event.
	_, data, _ := strings.Cut(string(raw), "data: ")
	var answer struct{ Result map[string]any }
	if err := json.Unmarshal([]byte(data), &answer); err != nil {
		t.Fatalf("%v in %s", err, raw)
	}
	return answer.Result
}

// listedTools returns every tools/list page s answers over HTTP.
func listedTools(t *testing.T, s *fastmcp.Server) []map[string]any {
	t.Helper()
	url := httptestServer(t, s).URL
	var pages []map[string]any
	params := map[string]any{}
	for {
		page := rpc(t, url, "tools/list", params)
		pages = append(pages, page)
		cursor, more := page["nextCursor"].(string)
		if !more {
			return pages
		}
		params = map[string]any{"cursor": cursor}
	}
}

// executions removes each tool's execution from pages, and returns them
// by tool name.
func executions(pages []map[string]any) map[string]any {
	found := map[string]any{}
	for _, page := range pages {
		tools, _ := page["tools"].([]any)
		for _, item := range tools {
			tool, _ := item.(map[string]any)
			if execution, ok := tool["execution"]; ok {
				name, _ := tool["name"].(string)
				found[name] = execution
				delete(tool, "execution")
			}
		}
	}
	return found
}

func TestTheToolsListAddsTaskSupportAndNothingElse(t *testing.T) {
	t.Parallel()
	ext := tasks.New(tasks.Tool("deploy", tasks.Optional), tasks.Tool("far", tasks.Optional),
		tasks.Tool("near", tasks.Required), tasks.Tool("tagged", tasks.Forbidden))
	without := listedTools(t, listingServer(t, nil))
	with := listedTools(t, listingServer(t, ext))

	found := executions(with)

	want := map[string]any{
		"deploy": map[string]any{"taskSupport": "optional"},
		"near":   map[string]any{"taskSupport": "required"},
		"c_sum":  map[string]any{"taskSupport": "required"},
	}
	if !reflect.DeepEqual(found, want) || !reflect.DeepEqual(with, without) || len(with) < 3 {
		t.Fatalf("got %v\nwith %v\nwithout %v", found, with, without)
	}
}
