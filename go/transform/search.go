package transform

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// SearchOptions configure [RegexSearch] and [BM25Search]. A zero field
// takes Python FastMCP's default.
type SearchOptions struct {
	// MaxResults is the most tools one search returns; 5 when zero. A
	// negative value panics.
	MaxResults int
	// AlwaysVisible names tools that stay in the list beside the search
	// tools.
	AlwaysVisible []string
	// SearchToolName names the search tool; "search_tools" when empty.
	SearchToolName string
	// CallToolName names the tool that calls a tool by name; "call_tool"
	// when empty.
	CallToolName string
	// Serialize returns the text a search answers with, for the tools it
	// found, which the result also holds as structuredContent.result. When
	// nil, a search answers with the tools as a JSON array, as tools/list
	// shows them.
	Serialize func(tools []*mcp.Tool) (string, error)
}

// RegexSearch returns a transform that lists only a search tool, a tool
// that calls a tool by name, and opts.AlwaysVisible, in place of every
// other tool. Python FastMCP's RegexSearchTransform. The search tool takes
// a case-insensitive RE2 pattern, up to 1000 characters, and finds the
// tools whose name, description, argument names, or argument descriptions
// it matches, in list order. An invalid or longer pattern finds nothing.
// A search stops after one second, as Python's does, or after matching
// 1 MiB of text, and returns what it found by then.
//
// A search reads the server's tools as a client's tools/list would,
// through its middleware, so it finds only what the caller may see, and
// leaves out tools for an app's page only ([fastmcp.ModelVisible]). The
// call tool calls only a tool a search could find, through the server's
// middleware. A tool the list leaves out still answers a direct call.
// Given to a mounted server with [fastmcp.WithTransforms], the search
// reads and calls that server's tools, as [fastmcp.ListTools] there lists
// them. The call tool passes a tool's input requests on to the client.
func RegexSearch(opts SearchOptions) fastmcp.Transform {
	s := newSearch(opts)
	s.searchTool = fastmcp.NewTool(s.searchName, func(ctx context.Context, args regexArgs) (*fastmcp.ToolResult, error) {
		return s.find(ctx, args.Pattern, s.regexMatches)
	}, fastmcp.Description(regexSearchDescription), fastmcp.OutputSchema(searchOutputSchema()))
	return s
}

type regexArgs struct {
	Pattern string `json:"pattern" jsonschema:"Case-insensitive regex pattern for tool names, descriptions, and parameters, up to 1000 characters; lookarounds and backreferences are not supported"`
}

// BM25Search returns a transform like [RegexSearch] whose search tool
// takes a query in natural language and finds the tools that rank highest
// for it by BM25 relevance over the same text. Python FastMCP's
// BM25SearchTransform.
func BM25Search(opts SearchOptions) fastmcp.Transform {
	s := newSearch(opts)
	s.searchTool = fastmcp.NewTool(s.searchName, func(ctx context.Context, args bm25Args) (*fastmcp.ToolResult, error) {
		return s.find(ctx, args.Query, bm25Matches)
	}, fastmcp.Description(bm25SearchDescription), fastmcp.OutputSchema(searchOutputSchema()))
	return s
}

type bm25Args struct {
	Query string `json:"query" jsonschema:"Natural language query to search for tools"`
}

const (
	regexSearchDescription = "Search for tools matching a regex pattern.\n\n" +
		"Returns matching tool definitions in the same format as list_tools.\n" +
		"Invalid, unsupported, or overlong patterns return an empty list."
	bm25SearchDescription = "Search for tools using natural language.\n\n" +
		"Returns matching tool definitions ranked by relevance,\nin the same format as list_tools."
	callToolDescription = "Call a tool by name with the given arguments.\n\n" +
		"Use this to execute tools discovered via search_tools."
)

// maxPatternLength is the longest pattern a regex search accepts.
const maxPatternLength = 1000

// A regex search stops at whichever comes first of searchTime and
// searchBytes of text matched. RE2 runs in time linear in the text, but a
// pattern of nested counted repetitions compiles to a large program, and
// such a pattern can take seconds on one tool's text.
const (
	searchTime  = time.Second
	searchBytes = 1 << 20
)

// regexMatches returns the first limit tools whose searchable text the
// pattern matches, ignoring case, among those it reaches within the
// search's budget.
func (s *search) regexMatches(tools []*mcp.Tool, pattern string, limit int) []*mcp.Tool {
	if len(pattern) > maxPatternLength {
		return nil
	}
	re, err := regexp.Compile("(?i)" + pattern)
	if err != nil {
		return nil
	}
	deadline := s.now().Add(s.budget)
	matched := 0
	var out []*mcp.Tool
	for _, t := range tools {
		text := searchableText(t)
		matched += len(text)
		if len(out) == limit || matched > s.maxBytes || s.now().After(deadline) {
			break
		}
		if re.MatchString(text) {
			out = append(out, t)
		}
	}
	return out
}

// search is the transform both searches share; matches is what differs.
type search struct {
	fastmcp.BaseTransform
	maxResults    int
	alwaysVisible []string
	serialize     func([]*mcp.Tool) (string, error)
	searchName    string
	searchTool    fastmcp.Tool
	callTool      fastmcp.Tool
	// now, budget, and maxBytes bound a regex search's work.
	now      func() time.Time
	budget   time.Duration
	maxBytes int
}

// catalogKey marks a listing a search makes of the server's tools, which
// the search passes through unchanged.
type catalogKey struct{ search *search }

type callArgs struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

// argumentsSchema returns the input schema of a tool that takes a name
// and optional arguments, which may be null, as Python's call_tool and
// get_prompt take them.
func argumentsSchema(nameDescription, argumentsDescription string) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"name": {Type: "string", Description: nameDescription},
			"arguments": {
				AnyOf: []*jsonschema.Schema{
					{Type: "object", AdditionalProperties: &jsonschema.Schema{}},
					{Type: "null"},
				},
				Default:     json.RawMessage("null"),
				Description: argumentsDescription,
			},
		},
		PropertyOrder:        []string{"name", "arguments"},
		Required:             []string{"name"},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
}

// searchOutputSchema is the output schema of a search tool: Python's, for
// a result that is the text a Serialize returns or the tools found.
func searchOutputSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{"result": {AnyOf: []*jsonschema.Schema{
			{Type: "string"},
			{Type: "array", Items: &jsonschema.Schema{Type: "object", AdditionalProperties: &jsonschema.Schema{}}},
		}}},
		Required: []string{"result"},
		Extra:    map[string]any{"x-fastmcp-wrap-result": true},
	}
}

func newSearch(opts SearchOptions) *search {
	if opts.MaxResults < 0 {
		panic(fmt.Sprintf("transform: SearchOptions.MaxResults is %d; it must not be negative", opts.MaxResults))
	}
	s := &search{
		maxResults:    cmp.Or(opts.MaxResults, 5),
		alwaysVisible: slices.Clone(opts.AlwaysVisible),
		serialize:     opts.Serialize,
		searchName:    cmp.Or(opts.SearchToolName, "search_tools"),
		now:           time.Now,
		budget:        searchTime,
		maxBytes:      searchBytes,
	}
	s.callTool = fastmcp.NewTool(cmp.Or(opts.CallToolName, "call_tool"), s.call,
		fastmcp.Description(callToolDescription),
		fastmcp.InputSchema(argumentsSchema("The name of the tool to call", "Arguments to pass to the tool")))
	return s
}

// find returns the result of a search: the tools that matches finds for
// text among those a search may find, as Python's search tool returns
// them, in structuredContent.result and as text. Python sends no text for
// no tools.
func (s *search) find(ctx context.Context, text string, matches func([]*mcp.Tool, string, int) []*mcp.Tool) (*fastmcp.ToolResult, error) {
	tools, err := s.catalog(ctx)
	if err != nil {
		return nil, err
	}
	tools = slices.DeleteFunc(tools, func(t *mcp.Tool) bool { return slices.Contains(s.alwaysVisible, t.Name) })
	found := matches(tools, text, s.maxResults)
	var result any
	var textOut string
	if s.serialize != nil {
		if textOut, err = s.serialize(found); err != nil {
			return nil, err
		}
		result = textOut
	} else {
		listed := make([]json.RawMessage, len(found))
		for i, t := range found {
			listed[i] = pythonToolJSON(t)
		}
		result = listed
		if len(found) > 0 {
			raw, _ := json.Marshal(listed)
			textOut = string(raw)
		}
	}
	structured, _ := json.Marshal(map[string]any{"result": result})
	res := &fastmcp.ToolResult{
		Content:           []mcp.Content{},
		StructuredContent: json.RawMessage(structured),
		Meta:              mcp.Meta{"fastmcp": map[string]any{"wrap_result": true}},
	}
	if textOut != "" {
		res.Content = append(res.Content, fastmcp.Text(textOut))
	}
	return res, nil
}

// catalog returns the tools the server lists to the caller, past this
// transform, which the model may see.
func (s *search) catalog(ctx context.Context) ([]*mcp.Tool, error) {
	tools, err := fastmcp.ListTools(context.WithValue(ctx, catalogKey{s}, true))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(tools, func(t *mcp.Tool) bool { return !fastmcp.ModelVisible(t.Meta) }), nil
}

// call calls a tool a search could find. The name comes from the model,
// so this is a second way into the server that no host mediates, and it
// reaches only what the model may discover.
func (s *search) call(ctx context.Context, args callArgs) (*fastmcp.ToolResult, error) {
	if args.Name == s.searchTool.Definition.Name || args.Name == s.callTool.Definition.Name {
		return nil, fastmcp.Errorf("%q is a search tool and cannot be called through %q", args.Name, s.callTool.Definition.Name)
	}
	tools, err := s.catalog(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(tools, func(t *mcp.Tool) bool { return t.Name == args.Name }) {
		return nil, fastmcp.Errorf("unknown tool %q", args.Name)
	}
	var given any
	if args.Arguments != nil {
		given = args.Arguments
	}
	return fastmcp.CallTool(ctx, args.Name, given)
}

func (s *search) ListTools(ctx context.Context, tools []*mcp.Tool) ([]*mcp.Tool, error) {
	if ctx.Value(catalogKey{s}) != nil {
		return tools, nil
	}
	out := slices.DeleteFunc(slices.Clone(tools), func(t *mcp.Tool) bool {
		return !slices.Contains(s.alwaysVisible, t.Name) || t.Name == s.searchTool.Definition.Name || t.Name == s.callTool.Definition.Name
	})
	return append(out, s.searchTool.Definition, s.callTool.Definition), nil
}

func (s *search) GetTool(ctx context.Context, name string, next fastmcp.GetToolFunc) (fastmcp.Tool, bool) {
	switch name {
	case s.searchTool.Definition.Name:
		return s.searchTool, true
	case s.callTool.Definition.Name:
		return s.callTool, true
	}
	return next(ctx, name)
}

// toolFieldOrder is the order of a tool's fields in Python's JSON.
var toolFieldOrder = []string{"name", "title", "description", "inputSchema", "outputSchema", "icons", "annotations", "_meta", "execution"}

// pythonToolJSON returns t as JSON with its fields in the order Python
// writes them, which a model reading the text sees.
func pythonToolJSON(t *mcp.Tool) json.RawMessage {
	raw, _ := json.Marshal(t)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	keys := slices.Collect(maps.Keys(fields))
	// toolFieldOrder has every field of an mcp.Tool.
	slices.SortFunc(keys, func(a, b string) int {
		return cmp.Compare(slices.Index(toolFieldOrder, a), slices.Index(toolFieldOrder, b))
	})
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		name, _ := json.Marshal(k)
		buf.Write(name)
		buf.WriteByte(':')
		buf.Write(fields[k])
	}
	buf.WriteByte('}')
	return buf.Bytes()
}

// searchableText returns what a search matches a tool against: its name,
// its description, and each argument's name and description.
func searchableText(t *mcp.Tool) string {
	parts := []string{t.Name}
	if t.Description != "" {
		parts = append(parts, t.Description)
	}
	in, _ := asObject(t.InputSchema)
	props, _ := in["properties"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(props)) {
		parts = append(parts, name)
		if prop, ok := props[name].(map[string]any); ok {
			if d, ok := prop["description"].(string); ok && d != "" {
				parts = append(parts, d)
			}
		}
	}
	return strings.Join(parts, " ")
}
