---
title: Transforms
description: Rename, reshape, hide, or add tools, and serve prompts, resources, and tool search as tools, by changing what a server or a mounted server serves.
---

A transform changes the components a server serves without changing the
code that registers them. It can rename a tool, change its arguments, hide
it, add a tool of its own, or turn prompts and resources into tools for
clients that only call tools. Transforms work as Python FastMCP's
`add_transform` and `transforms=` do.

The `transform` package has the transforms Python FastMCP ships:

| Transform | What it does | Python FastMCP |
| --- | --- | --- |
| `transform.Tools` | Renames and redescribes tools, and renames, retypes, hides, or sets defaults for their arguments. | `ToolTransform`, `Tool.from_tool`, `ArgTransform` |
| `transform.PromptsAsTools` | Adds `list_prompts` and `get_prompt` tools. | `PromptsAsTools` |
| `transform.ResourcesAsTools` | Adds `list_resources` and `read_resource` tools. | `ResourcesAsTools` |
| `transform.RegexSearch` | Lists a `search_tools` tool that finds tools by a regular expression, and a `call_tool` tool, in place of the tools. | `RegexSearchTransform` |
| `transform.BM25Search` | The same, ranking tools by BM25 relevance to a natural-language query. | `BM25SearchTransform` |

## Adding a transform

`Server.AddTransform` applies a transform to everything the server serves:
its own components, its providers' components, and the components of the
servers it mounts. `fastmcp.WithTransforms` applies transforms to one
provider or mounted server only, before its namespace:

```go
func ExampleWithTransforms() {
	gateway := fastmcp.New("gateway")
	// The transform sees the mounted server's names; the namespace applies
	// after it.
	gateway.Mount(greeterServer(), fastmcp.WithTransforms(versioned{}), fastmcp.WithNamespace("hello"))

	showToolsAndCall(gateway, "hello_v1_greet", map[string]string{"name": "Ada"})
	// Output:
	// hello_v1_greet
	// Hello, Ada!
}
```

Transforms stack in the order they are added: each one sees the components
as the transforms before it left them. A transform sees only the
components the caller may see, after [auth checks](auth-checks.md) have
hidden the rest. A tool's own auth checks also run on the tool as the
transforms leave it, as Python FastMCP runs them, so a transform that
gives a tool a restricted tag hides it from callers without the scope.

[Visibility](visibility.md) rules, the server's and the caller's, judge
a component as the server's transforms serve it, as Python FastMCP
filters enabled components after all transforms: a tool renamed from
`deploy` to `ship` is disabled by `Match{Names: []string{"ship"}}`, and
`Match{Names: []string{"deploy"}}` no longer reaches it. This holds on
every path to the component: a list, a call, a get or read, the tools
`PromptsAsTools` and `ResourcesAsTools` serve, and a handler's own
`GetPrompt`, `ReadResource`, and `CallTool`. When the newest version of
a component is disabled in its transformed form, the newest version that
is not answers, as it does without transforms. Version filters judge the
versions as registered.

To find a component's transformed form, the server lists that component
alone through its transforms, and takes what they list beyond what they
list for an empty list. A custom transform whose output for one
component depends on the rest of the list is judged on that component
alone. When a transform lists several aliases for the same component,
the server checks each alias separately. Disabling one leaves the others
available. The original name counts only if the transform lists it too.

For a local registration or a direct mount of a server without transforms,
each alias lists its own available versions and serves the newest of those
by default. An explicit version or range selects one version and fails
if that version is hidden under the requested alias. The server reruns
the full list transforms once per alias whose versions differ from the
source's. For a direct mount it also asks the child to list that version
through its middleware, so the alias gets the correct schema.

When a transform fails or panics on that one-component list, or on an
empty one, and any rule applies, the component is disabled. A component
a transform leaves out of the list, as a search transform does, is judged
under its own name.

A get or read also checks how the prompt, resource, or template appears
in the full list. Skills and resource updates check the URI they publish.
A call checks the tool the transforms serve. A completion request names
a prompt or template as the transforms list it and reaches the completer
of the component below them.

`ToolProvider` and `Server.MountedTool` follow a tool through the
server's transforms and a provider's or mounted server's, so a renamed
tool maps to the provider that serves it and that provider's name for
it. A tool a transform serves of its own, such as `search_tools`, has no
provider. `Server.ToolNameBeforeTransforms` returns the name a tool has
below the server's transforms, so an extension that keys its settings by
tool name, as the tasks extension does, finds the setting for a renamed
tool.

A call over HTTP has its `Mcp-Param-*` headers checked once: against the
tool the client called, as the transforms serve it, with the arguments
the client sent. A renamed argument keeps its header binding, also on a
mounted server's tool, and a tool the transforms hide, or serve under
another name, answers a mismatched header as an unknown tool does. A
handler's own `CallTool` is not checked against the client's headers.

## Changing tools

`transform.Tools` takes a `ToolConfig` for each tool, by the tool's name.
The tool keeps whatever its config leaves empty. An `Arg` changes one
argument: its name, description, default, type, or examples; `Hide`
removes it from the schema and sends its `Default` or `DefaultFunc` value
on each call; `Required` makes the client give it.

```go
func ExampleTools() {
	s := searchServer()
	s.AddTransform(transform.Tools(map[string]transform.ToolConfig{
		"search": {
			Name:        "find_products",
			Description: "Find products by name.",
			Arguments: map[string]transform.Arg{
				"q":     {Name: "query"},
				"debug": {Hide: true, Default: true},
			},
		},
	}))

	show(s, "find_products", map[string]any{"query": "lamp"})
	// Output:
	// find_products(limit, query)
	// q=lamp limit=10 debug=true
}
```

A tool's old name stops working once a config renames it. If the new
name already belongs to another tool, the renamed tool takes its place
in listings and calls. It keeps its own task mode and annotations unless
the config replaces the annotations. If the source is absent or hidden,
the original tool at the destination remains available to callers who
can see it. Python FastMCP 4.2.8 can list that tool but refuse the call
when the source is absent.

When a config cannot apply because it names an argument the tool
does not have or hides a required argument with no default, the server
hides that tool and logs the reason once.

`ToolConfig.Fn` replaces the call. It gets the arguments the client sent,
with defaults applied, and a `transform.Forward` that calls the original
tool. `Forward.Call` takes the arguments by their new names and maps them
back; `Forward.CallRaw` takes the original tool's arguments as they are:

```go
func ExampleForward_Call() {
	s := searchServer()
	s.AddTransform(transform.Tools(map[string]transform.ToolConfig{
		"search": {
			Arguments: map[string]transform.Arg{"q": {Name: "query"}},
			Fn: func(ctx context.Context, args map[string]any, forward transform.Forward) (*fastmcp.ToolResult, error) {
				// Call takes the transformed names and maps them back.
				query, _ := args["query"].(string)
				args["query"] = strings.ToLower(query)
				return forward.Call(ctx, args)
			},
		},
	}))

	show(s, "search", map[string]any{"query": "LAMP"})
	// Output:
	// search(debug, limit, query)
	// q=lamp limit=10 debug=false
}
```

## Prompts and resources as tools

`transform.PromptsAsTools` and `transform.ResourcesAsTools` add tools that
list and read the server's prompts and resources, for clients that call
tools and nothing else. The tools answer with the JSON Python FastMCP's
tools answer with:

```go
func ExampleResourcesAsTools() {
	s := fastmcp.New("docs")
	fastmcp.AddResource(s, "docs://readme", func(context.Context) (string, error) { return "Read me.", nil })
	s.AddTransform(transform.ResourcesAsTools())

	show(s, "read_resource", map[string]any{"uri": "docs://readme"})
	// Output:
	// list_resources()
	// read_resource(uri)
	// Read me.
}
```

## Tool search

A server with many tools fills a model's context with their definitions.
`transform.RegexSearch` and `transform.BM25Search` list two tools in place
of the server's tools: one that searches them and returns the definitions
that match, and `call_tool`, which calls a tool by name. Tools stay
callable by their own names; the transforms change only the list.
`SearchOptions` sets how many results a search returns, which tools stay
listed, the two tools' names, and how results are written. A search
answers as Python's does: the tools it found in `structuredContent.result`,
and as JSON text, with no text when it found nothing. A regex search stops
after one second or 1 MiB of text, and returns what it found by then.

```go
func ExampleSearchOptions() {
	s := toolbox()
	s.AddTransform(transform.BM25Search(transform.SearchOptions{
		MaxResults:     1,
		AlwaysVisible:  []string{"get_weather"},
		SearchToolName: "find_tools",
		CallToolName:   "run_tool",
	}))

	show(s, "run_tool", map[string]any{"name": "convert_currency"})
	// Output:
	// find_tools(query)
	// get_weather()
	// run_tool(arguments, name)
	// convert_currency ran
}
```

The search covers the tools a model may see: a tool an
[app](apps.md) keeps for its page only is not found and not callable
through `call_tool`. A search transform given to a mounted server, with
`WithTransforms` or the server's own `AddTransform`, searches and calls
that server's tools only, by the names they have before the namespace.

`call_tool`, `get_prompt`, and `read_resource` pass a component's input
requests on to the client, and its answers back, as Python's do.

## Writing a transform

A transform implements `fastmcp.Transform`. Each `List` method takes the
components the layer below lists and returns the ones the client sees.
`GetTool`, `ReadResource`, and `GetPrompt` find what a call reaches by the
name the client used, and call `next` to ask the layer below. Embed
`fastmcp.BaseTransform` to pass the rest through:

```go
type versioned struct{ fastmcp.BaseTransform }

func (versioned) ListTools(_ context.Context, tools []*mcp.Tool) ([]*mcp.Tool, error) {
	out := make([]*mcp.Tool, len(tools))
	for i, t := range tools {
		c := *t // the server shares its tools, so change a copy
		c.Name = "v1_" + t.Name
		out[i] = &c
	}
	return out, nil
}

func (versioned) GetTool(ctx context.Context, name string, next fastmcp.GetToolFunc) (fastmcp.Tool, bool) {
	inner, ok := strings.CutPrefix(name, "v1_")
	if !ok {
		return fastmcp.Tool{}, false
	}
	tool, found := next(ctx, inner)
	if found && tool.Definition != nil {
		c := *tool.Definition
		c.Name = name
		tool.Definition = &c
	}
	return tool, found
}
```

A `fastmcp.Tool` pairs a tool's definition with the handler that answers
its calls. The request the handler gets names the tool by the name it was
found by, so a transform that renames a tool needs no other change to the
request. Build a tool of the transform's own with `fastmcp.NewTool`, which
takes the same function and options as `fastmcp.AddTool`:

```go
type shouting struct {
	fastmcp.BaseTransform
	shout fastmcp.Tool
}

func newShouting() shouting {
	return shouting{shout: fastmcp.NewTool("shout", func(_ context.Context, in struct {
		Text string `json:"text"`
	},
	) (string, error) {
		return strings.ToUpper(in.Text), nil
	}, fastmcp.Description("Repeat the text in capitals."))}
}

func (s shouting) ListTools(_ context.Context, tools []*mcp.Tool) ([]*mcp.Tool, error) {
	return append(tools, s.shout.Definition), nil
}

func (s shouting) GetTool(ctx context.Context, name string, next fastmcp.GetToolFunc) (fastmcp.Tool, bool) {
	if name == s.shout.Definition.Name {
		return s.shout, true
	}
	return next(ctx, name)
}
```

When the server masks errors, it masks the errors that a transform's own
tool returns as it masks its other tools' errors. Errors from the layer below reach the client as
that layer sent them. A tool's handler can call another tool of the same
server with `fastmcp.CallTool`.

## What differs from Python FastMCP

- When a mount uses options, the child has transforms of its own, or
  the component comes from a deeper mount, a parent transform sees
  only the version the child lists. Apply alias and visibility rules
  where the component is registered to select versions independently.
- `ToolConfig.Fn` takes the arguments as a map, checked against the
  transformed schema; Python builds the schema from the function's
  signature.
- `ToolConfig` has no `enabled` or `version`.
- A search transform given to a mounted server with `WithTransforms`
  searches that server. Python's provider-level search transform lists
  its tools outside the namespace and cannot serve them.
- A negative `SearchOptions.MaxResults` panics; Python slices with it.
