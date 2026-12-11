package fastmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A ToolAdvertiser is an [Extension] that adds fields of its own to the
// tools a client lists, such as the tasks extension's
// execution.taskSupport, which go-sdk's [mcp.Tool] has no field for.
//
// The server calls AdvertiseTool for each tool in the tools/list answer
// it sends the client, after every middleware layer, with the context of
// the request, where [LookupTool], [ToolProvider], and
// [Server.MountedTool] work. The fields it returns follow the tool's own
// in the tool's JSON. A field the tool already has, such as name or
// inputSchema, is left as it is, as is a field an earlier extension
// added, and a value that cannot be encoded is left out; each is logged. An AdvertiseTool that panics adds nothing to
// that tool, and the panic is logged with its stack. A mounted server's
// extensions are not asked: the server the client lists does the
// advertising for every tool it lists.
type ToolAdvertiser interface {
	Extension
	AdvertiseTool(ctx context.Context, tool *mcp.Tool) map[string]any
}

// Extension returns the extension registered on s with the identifier
// id, and false when there is none.
func (s *Server) Extension(id string) (Extension, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.extension(id)
	return e, e != nil
}

// toolFields are the JSON names of [mcp.Tool]'s own fields, which no
// advertiser may replace.
var toolFields = func() map[string]bool {
	fields := map[string]bool{}
	for _, f := range reflect.VisibleFields(reflect.TypeFor[mcp.Tool]()) {
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" && name != "-" {
			fields[name] = true
		}
	}
	return fields
}()

// advertiseTools returns res with the fields s's advertisers add to each
// tool, or res itself when it is not a tool list or s has no advertiser.
// terminal and req are the chain's, so that lookups in an advertiser work
// as they do in middleware.
func (s *Server) advertiseTools(ctx context.Context, req mcp.Request, terminal mcp.MethodHandler, res mcp.Result) mcp.Result {
	list, ok := res.(*mcp.ListToolsResult)
	if !ok {
		return res
	}
	s.mu.Lock()
	var advertisers []ToolAdvertiser
	for _, e := range s.extensions {
		if a, ok := e.Extension.(ToolAdvertiser); ok {
			advertisers = append(advertisers, a)
		}
	}
	s.mu.Unlock()
	if len(advertisers) == 0 {
		return res
	}
	// One lookup cache serves every tool, so that advertisers that look
	// tools up read each list once for the whole page.
	ctx = withToolLookups(withChain(ctx, s, terminal, req))
	out := &advertisedTools{ListToolsResult: list, fields: make([][]byte, len(list.Tools))}
	for i, tool := range list.Tools {
		added := map[string]string{}
		for _, a := range advertisers {
			out.fields[i] = append(out.fields[i], s.toolMembers(ctx, a, tool, added)...)
		}
	}
	return out
}

// toolMembers returns the fields a adds to tool, each encoded as a JSON
// object member with a leading comma. added holds the fields that earlier
// advertisers added to tool, by the extension that added each; a field
// one of them added is left out, because a JSON object with a name twice
// means different things to different readers.
func (s *Server) toolMembers(ctx context.Context, a ToolAdvertiser, tool *mcp.Tool, added map[string]string) []byte {
	fields := s.askAdvertiser(ctx, a, tool)
	var members []byte
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		if toolFields[key] {
			s.logger().Warn("fastmcp: an extension advertised a field the tool has", "extension", a.Identifier(), "tool", tool.Name, "field", key)
			continue
		}
		if first, taken := added[key]; taken {
			s.logger().Warn("fastmcp: an extension advertised a field another extension added first",
				"extension", a.Identifier(), "first", first, "tool", tool.Name, "field", key)
			continue
		}
		value, err := json.Marshal(fields[key])
		if err != nil {
			s.logger().Warn("fastmcp: an extension advertised a field that cannot be encoded", "extension", a.Identifier(), "tool", tool.Name, "field", key, "error", err)
			continue
		}
		name, _ := json.Marshal(key)
		members = fmt.Appendf(members, ",%s:%s", name, value)
		added[key] = a.Identifier()
	}
	return members
}

// askAdvertiser calls a's AdvertiseTool, and returns no fields when it
// panics, so that one extension's bug does not fail the listing.
func (s *Server) askAdvertiser(ctx context.Context, a ToolAdvertiser, tool *mcp.Tool) map[string]any {
	defer func() {
		if p := recover(); p != nil {
			s.logger().Error("fastmcp: an extension's AdvertiseTool panicked",
				"extension", a.Identifier(), "tool", tool.Name, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
		}
	}()
	return a.AdvertiseTool(ctx, tool)
}

// advertisedTools is a tools/list result with fields added to its tools.
// It embeds the result, so the SDK sets its resultType as it sets the
// result's, and everything else the result holds goes out as it is.
type advertisedTools struct {
	*mcp.ListToolsResult
	// fields holds, for each tool, the members to add to its JSON object.
	fields [][]byte
}

// MarshalJSON encodes the result as go-sdk does, with each tool's added
// members after its own.
func (a *advertisedTools) MarshalJSON() ([]byte, error) {
	raw, err := json.Marshal(a.ListToolsResult)
	if err != nil {
		return nil, err
	}
	// raw and the tools in it encoded, so they decode and encode again,
	// each tool as an object.
	var top map[string]json.RawMessage
	_ = json.Unmarshal(raw, &top)
	tools := make([]json.RawMessage, len(a.Tools))
	for i, tool := range a.Tools {
		encoded, _ := json.Marshal(tool)
		tools[i] = append(encoded[:len(encoded)-1:len(encoded)-1], append(a.fields[i], '}')...)
	}
	top["tools"], _ = json.Marshal(tools)
	return json.Marshal(top)
}
