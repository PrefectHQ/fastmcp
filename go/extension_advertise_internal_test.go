package fastmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// advertiser is an extension that advertises what fields returns for each
// tool, or panics when fields is nil.
type advertiser struct {
	BaseExtension
	id     string
	fields map[string]any
}

func (a advertiser) Identifier() string { return a.id }

func (a advertiser) AdvertiseTool(context.Context, *mcp.Tool) map[string]any {
	if a.fields == nil {
		panic("advertiser broke")
	}
	return a.fields
}

// advertisedJSON returns the tools/list result JSON that a server with
// the advertisers sends for one tool, and what the server logged.
func advertisedJSON(t *testing.T, advertisers ...advertiser) (string, string) {
	t.Helper()
	var logs bytes.Buffer
	opts := []ServerOption{WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))}
	for _, a := range advertisers {
		opts = append(opts, WithExtension(a))
	}
	s := New("s", opts...)
	list := &mcp.ListToolsResult{NextCursor: "c", Tools: []*mcp.Tool{{Name: "t", InputSchema: map[string]any{"type": "object"}}}}
	raw, err := json.Marshal(s.advertiseTools(t.Context(), &mcp.ListToolsRequest{}, nil, list))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), logs.String()
}

func TestAdvertisedFieldsFollowTheToolsOwn(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		advertisers []advertiser
		want, log   string
	}{
		"none": {nil, `{"ttlMs":0,"cacheScope":"","nextCursor":"c","tools":[{"inputSchema":{"type":"object"},"name":"t"}]}`, ""},
		"two extensions": {
			[]advertiser{{id: "a", fields: map[string]any{"z": 1, "y": true}}, {id: "b", fields: map[string]any{"x": "v"}}},
			`{"ttlMs":0,"cacheScope":"","nextCursor":"c","tools":[{"inputSchema":{"type":"object"},"name":"t","y":true,"z":1,"x":"v"}]}`, "",
		},
		"a field the tool has": {
			[]advertiser{{id: "a", fields: map[string]any{"name": "u", "inputSchema": 1, "x": 1}}},
			`{"ttlMs":0,"cacheScope":"","nextCursor":"c","tools":[{"inputSchema":{"type":"object"},"name":"t","x":1}]}`,
			"advertised a field the tool has",
		},
		"a value that cannot be encoded": {
			[]advertiser{{id: "a", fields: map[string]any{"bad": func() {}, "x": 1}}},
			`{"ttlMs":0,"cacheScope":"","nextCursor":"c","tools":[{"inputSchema":{"type":"object"},"name":"t","x":1}]}`,
			"cannot be encoded",
		},
		"a field another extension added first": {
			[]advertiser{{id: "a", fields: map[string]any{"x": 1}}, {id: "b", fields: map[string]any{"x": 2, "y": 3}}},
			`{"ttlMs":0,"cacheScope":"","nextCursor":"c","tools":[{"inputSchema":{"type":"object"},"name":"t","x":1,"y":3}]}`,
			"another extension added first\" extension=b first=a",
		},
		"a panic": {
			[]advertiser{{id: "a"}, {id: "b", fields: map[string]any{"x": 1}}},
			`{"ttlMs":0,"cacheScope":"","nextCursor":"c","tools":[{"inputSchema":{"type":"object"},"name":"t","x":1}]}`,
			"advertiser broke",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, logs := advertisedJSON(t, c.advertisers...)

			if !jsonEqual(got, c.want) || !strings.Contains(logs, c.log) {
				t.Fatalf("got %s, logged %q", got, logs)
			}
		})
	}
}

// jsonEqual reports whether two tools/list results hold the same values,
// with each tool's members in the same order.
func jsonEqual(a, b string) bool {
	var x, y map[string]json.RawMessage
	_ = json.Unmarshal([]byte(a), &x)
	_ = json.Unmarshal([]byte(b), &y)
	xa, _ := json.Marshal(x)
	ya, _ := json.Marshal(y)
	return string(xa) == string(ya) && string(x["tools"]) == string(y["tools"])
}

func TestAPanicInAdvertiseToolIsLoggedWithItsStack(t *testing.T) {
	t.Parallel()
	_, logs := advertisedJSON(t, advertiser{id: "a"})

	if !strings.Contains(logs, "AdvertiseTool panicked") || !strings.Contains(logs, "goroutine") {
		t.Fatalf("logged %q", logs)
	}
}

func TestOnlyAToolsListIsAdvertised(t *testing.T) {
	t.Parallel()
	s := New("s", WithExtension(advertiser{id: "a", fields: map[string]any{"x": 1}}))
	prompts := &mcp.ListPromptsResult{}

	if got := s.advertiseTools(t.Context(), &mcp.ListPromptsRequest{}, nil, prompts); got != prompts {
		t.Fatalf("got %#v", got)
	}
}

func TestAToolListThatCannotBeEncodedFailsWithAdvertisedFields(t *testing.T) {
	t.Parallel()
	list := &advertisedTools{ListToolsResult: &mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "t", InputSchema: func() {}}}}, fields: [][]byte{nil}}

	if _, err := list.MarshalJSON(); err == nil {
		t.Fatal("encoded a tool whose schema is a func")
	}
}

func TestServerExtensionFindsARegisteredExtension(t *testing.T) {
	t.Parallel()
	a := advertiser{id: "a", fields: map[string]any{}}
	s := New("s", WithExtension(a))

	got, found := s.Extension("a")
	_, missing := s.Extension("b")

	if _, same := got.(advertiser); !found || !same || got.Identifier() != "a" || missing {
		t.Fatalf("got %v %v, then %v", got, found, missing)
	}
}
