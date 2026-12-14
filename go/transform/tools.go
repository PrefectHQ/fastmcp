package transform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/internal/schema"
)

// A ToolConfig changes one tool: its name, its description and other
// details, and its arguments. Python FastMCP's ToolTransformConfig, with
// the transform_fn of Tool.from_tool as Fn. A zero field keeps what the
// tool has.
type ToolConfig struct {
	// Name is the name the tool is listed and called by. The old name no
	// longer reaches it.
	Name string
	// Title and Description replace the tool's.
	Title, Description string
	// Tags replace the tool's tags, which _meta.fastmcp.tags holds.
	Tags []string
	// Meta replaces the tool's _meta, except that the fastmcp and ui
	// entries the tool has are kept, merged under Meta's own, because the
	// server and the MCP Apps extension read them.
	Meta map[string]any
	// Annotations replace the tool's.
	Annotations *mcp.ToolAnnotations
	// OutputSchema replaces the tool's output schema.
	OutputSchema *jsonschema.Schema
	// Arguments changes the tool's arguments, each by its name in the
	// tool. An argument not named here passes through unchanged.
	Arguments map[string]Arg
	// Fn, when set, answers calls in place of the tool. It gets the
	// arguments by their new names, validated and with their defaults,
	// and forward, which calls the tool. An error it returns is a tool
	// error; see [fastmcp.Transform]. A nil result is an empty one.
	Fn func(ctx context.Context, args map[string]any, forward Forward) (*fastmcp.ToolResult, error)
}

// An Arg changes one argument of a tool. Python FastMCP's ArgTransform. A
// zero field keeps what the argument has.
type Arg struct {
	// Name is the name clients give the argument by.
	Name string
	// Description replaces the argument's description.
	Description string
	// Default makes the argument optional with this default, which the
	// tool gets when a client leaves the argument out. Use
	// json.RawMessage("null") for a null default.
	Default any
	// DefaultFunc makes a value for a hidden argument on every call, such
	// as a request ID. It needs Hide, because a schema cannot show it.
	DefaultFunc func() any
	// Type replaces the argument's schema, keeping its title,
	// description, default, examples, and x- annotations.
	Type *jsonschema.Schema
	// Hide leaves the argument out of the schema. The tool gets Default,
	// or DefaultFunc's value, or else its own default for the argument.
	Hide bool
	// Required makes the argument required, dropping its default.
	Required bool
	// Examples replaces the argument's examples.
	Examples any
}

// check returns an error for an Arg whose fields contradict each other,
// with Python's messages.
func (a Arg) check() error {
	switch {
	case a.Default != nil && a.DefaultFunc != nil:
		return errors.New("cannot set both Default and DefaultFunc")
	case a.DefaultFunc != nil && !a.Hide:
		return errors.New("DefaultFunc can only be used with Hide, since a schema cannot show it")
	case a.Required && (a.Default != nil || a.DefaultFunc != nil):
		return errors.New("a required argument cannot have a default")
	case a.Hide && a.Required:
		return errors.New("a hidden argument cannot be required, since clients cannot give it")
	}
	return nil
}

// Tools returns a transform that changes each tool configs names, by its
// name in the layer below, and passes every other tool through. Python
// FastMCP's ToolTransform. A renamed tool is listed and called by its new
// name only.
//
// A config is checked against its tool when the tool is listed or
// called, since a provider may add the tool at any time. One that cannot
// apply, such as one that hides a required argument with no default or
// names an argument the tool does not have, hides the tool, and the
// error is logged once with [slog.Default].
//
// Tools panics when two configs give tools the same name, or an [Arg]
// contradicts itself.
func Tools(configs map[string]ToolConfig) fastmcp.Transform {
	t := &toolTransform{configs: maps.Clone(configs), original: map[string]string{}, reported: map[string]bool{}}
	for _, from := range slices.Sorted(maps.Keys(configs)) {
		cfg := configs[from]
		to := cfg.Name
		if to == "" {
			to = from
		}
		if other, taken := t.original[to]; taken {
			panic(fmt.Sprintf("transform: Tools: %q and %q both become %q", other, from, to))
		}
		t.original[to] = from
		for _, name := range slices.Sorted(maps.Keys(cfg.Arguments)) {
			if err := cfg.Arguments[name].check(); err != nil {
				panic(fmt.Sprintf("transform: Tools: tool %q, argument %q: %v", from, name, err))
			}
		}
	}
	return t
}

type toolTransform struct {
	fastmcp.BaseTransform
	configs map[string]ToolConfig
	// original maps each name a tool is served by to its name below.
	original map[string]string

	mu sync.Mutex
	// reported holds the tools whose config failed, so that each failure
	// is logged once.
	reported map[string]bool
}

func (t *toolTransform) ListTools(_ context.Context, tools []*mcp.Tool) ([]*mcp.Tool, error) {
	out := make([]*mcp.Tool, 0, len(tools))
	renamed := make(map[string]*mcp.Tool)
	for _, tool := range tools {
		cfg, ok := t.configs[tool.Name]
		if !ok {
			out = append(out, tool)
			continue
		}
		if shaped, err := shape(cfg, tool); err == nil {
			out = append(out, shaped.def)
			if shaped.def.Name != tool.Name {
				renamed[shaped.def.Name] = shaped.def
			}
		} else {
			t.report(tool.Name, err)
		}
	}
	// GetTool resolves a successful rename before the tool it shadows.
	// Keep that definition even when the shadowed name sorts first.
	return slices.DeleteFunc(out, func(tool *mcp.Tool) bool {
		winner := renamed[tool.Name]
		return winner != nil && winner != tool
	}), nil
}

func (t *toolTransform) GetTool(ctx context.Context, name string, next fastmcp.GetToolFunc) (fastmcp.Tool, bool) {
	original, renamed := t.original[name]
	if !renamed {
		original = name
	}
	cfg, configured := t.configs[original]
	tool, ok := next(ctx, original)
	if !configured {
		return tool, ok
	}
	if !ok || tool.Definition == nil {
		return t.fallback(ctx, name, next)
	}
	shaped, err := shape(cfg, tool.Definition)
	if err != nil {
		t.report(original, err)
		return t.fallback(ctx, name, next)
	}
	if shaped.def.Name != name {
		return fastmcp.Tool{}, false
	}
	// The tool found keeps what it carries, such as the server's auth
	// checks, which then see the changed definition.
	tool.Call = shaped.call(cfg.Fn, tool)
	tool.Definition = shaped.def
	return tool, true
}

// If a rename has no visible source or cannot apply, ListTools keeps
// the tool already served under that name unless it too has a config.
func (t *toolTransform) fallback(ctx context.Context, name string, next fastmcp.GetToolFunc) (fastmcp.Tool, bool) {
	if _, taken := t.configs[name]; taken {
		return fastmcp.Tool{}, false
	}
	tool, ok := next(ctx, name)
	return tool, ok && tool.Definition != nil && tool.Definition.Name == name
}

// report logs that the config of the tool name cannot apply, once.
func (t *toolTransform) report(name string, err error) {
	t.mu.Lock()
	seen := t.reported[name]
	t.reported[name] = true
	t.mu.Unlock()
	if !seen {
		slog.Default().Error("transform: a tool transform cannot apply, so the tool is hidden", "tool", name, "error", err)
	}
}

// A shapedTool is a tool as a config changes it: its definition, and how
// its arguments map to the tool's.
type shapedTool struct {
	def   *mcp.Tool
	input *schema.Schema
	// parentName is the tool's name in the layer below.
	parentName string
	// toParent maps each argument's new name to its name in the tool.
	toParent map[string]string
	required []string
	// hidden are the hidden arguments with a value of their own, by name
	// in the tool.
	hidden map[string]Arg
}

// shape applies cfg to parent, or returns why it cannot.
func shape(cfg ToolConfig, parent *mcp.Tool) (*shapedTool, error) {
	in, err := asObject(parent.InputSchema)
	if err != nil {
		return nil, err
	}
	props, _ := in["properties"].(map[string]any)
	parentRequired := map[string]bool{}
	if req, ok := in["required"].([]any); ok {
		for _, r := range req {
			if name, ok := r.(string); ok {
				parentRequired[name] = true
			}
		}
	}
	var unknown []string
	for name := range cfg.Arguments {
		if _, ok := props[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return nil, fmt.Errorf("unknown arguments %s; tool %q has %s",
			strings.Join(unknown, ", "), parent.Name, strings.Join(slices.Sorted(maps.Keys(props)), ", "))
	}

	sh := &shapedTool{parentName: parent.Name, toParent: map[string]string{}, hidden: map[string]Arg{}}
	newProps := map[string]any{}
	var order []string
	for _, old := range propertyOrder(parent.InputSchema) {
		arg := cfg.Arguments[old]
		if arg.Hide {
			hasValue := arg.Default != nil || arg.DefaultFunc != nil
			if !hasValue && parentRequired[old] {
				return nil, fmt.Errorf("hidden argument %q is required by the tool and has no Default or DefaultFunc", old)
			}
			if hasValue {
				sh.hidden[old] = arg
			}
			continue
		}
		name, prop, required := reshape(old, props[old], arg, parentRequired[old])
		if _, dup := newProps[name]; dup {
			return nil, fmt.Errorf("more than one argument would be named %q", name)
		}
		newProps[name] = prop
		order = append(order, name)
		sh.toParent[name] = old
		if required {
			sh.required = append(sh.required, name)
		}
	}
	if sh.required == nil {
		sh.required = []string{}
	}
	out := map[string]any{"type": "object", "properties": newProps, "required": sh.required, "additionalProperties": false}
	defs, _ := in["$defs"].(map[string]any)
	if defs = usedDefs(newProps, defs); len(defs) > 0 {
		out["$defs"] = defs
	}
	if sh.input, err = compile(out); err != nil {
		return nil, err
	}

	def := *parent
	def.InputSchema = orderedSchema(out, order)
	def.Name = or(cfg.Name, parent.Name)
	def.Title = or(cfg.Title, parent.Title)
	def.Description = or(cfg.Description, parent.Description)
	if cfg.Annotations != nil {
		def.Annotations = cfg.Annotations
	}
	if cfg.OutputSchema != nil {
		def.OutputSchema = cfg.OutputSchema
	}
	def.Meta = meta(parent.Meta, cfg.Meta, cfg.Tags)
	sh.def = &def
	return sh, nil
}

// reshape returns an argument's name, schema, and whether it is required,
// as arg changes them.
func reshape(old string, given any, arg Arg, required bool) (string, map[string]any, bool) {
	prop := map[string]any{}
	if m, ok := given.(map[string]any); ok {
		prop = maps.Clone(m)
	}
	if arg.Description != "" {
		prop["description"] = arg.Description
	}
	if arg.Required {
		required = true
		delete(prop, "default")
	}
	if arg.Default != nil {
		prop["default"] = arg.Default
		required = false
	}
	if arg.Type != nil {
		// A schema always marshals and decodes to an object.
		typed, _ := asObject(arg.Type)
		maps.DeleteFunc(prop, func(key string, _ any) bool { return !kept(key) })
		for key, value := range typed {
			if _, set := prop[key]; !set || !kept(key) {
				prop[key] = value
			}
		}
	}
	if arg.Examples != nil {
		prop["examples"] = arg.Examples
	}
	return or(arg.Name, old), prop, required
}

// kept reports whether a schema keyword describes an argument rather than
// its type, so that Arg.Type keeps it.
func kept(key string) bool {
	switch key {
	case "title", "description", "deprecated", "readOnly", "writeOnly", "default", "examples", "example":
		return true
	}
	return strings.HasPrefix(key, "x-")
}

// meta returns the _meta of a changed tool: parent's, or override with
// parent's fastmcp and ui entries kept, and tags in place of the tool's
// when there are any.
func meta(parent mcp.Meta, override map[string]any, tags []string) mcp.Meta {
	out := maps.Clone(map[string]any(parent))
	if override != nil {
		out = maps.Clone(override)
		for _, ns := range []string{"fastmcp", "ui"} {
			kept, ok := parent[ns].(map[string]any)
			if !ok || len(kept) == 0 {
				continue
			}
			merged := maps.Clone(kept)
			if given, ok := override[ns].(map[string]any); ok {
				maps.Copy(merged, given)
			}
			out[ns] = merged
		}
	}
	if len(tags) > 0 {
		if out == nil {
			out = map[string]any{}
		}
		ns, _ := out["fastmcp"].(map[string]any)
		ns = maps.Clone(ns)
		if ns == nil {
			ns = map[string]any{}
		}
		sorted := slices.Clone(tags)
		slices.Sort(sorted)
		ns["tags"] = slices.Compact(sorted)
		out["fastmcp"] = ns
	}
	return out
}

// asObject returns a schema given as any value that marshals to JSON as
// a map.
func asObject(given any) (map[string]any, error) {
	out := map[string]any{}
	if given == nil {
		return out, nil
	}
	raw, err := json.Marshal(given)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// compile resolves a schema built as a map.
func compile(given map[string]any) (*schema.Schema, error) {
	raw, err := json.Marshal(given)
	if err != nil {
		return nil, err
	}
	var js jsonschema.Schema
	if err := json.Unmarshal(raw, &js); err != nil {
		return nil, err
	}
	return schema.From(&js)
}

func or(s, otherwise string) string {
	if s != "" {
		return s
	}
	return otherwise
}
