---
title: Tools
description: Expose Go functions as operations that a model can call, with schemas built from Go types.
---

A tool is an operation a model can call: search an index, create a ticket,
convert a unit. The client lists the server's tools, the model picks one and
sends arguments that match its input schema, and the server runs the Go
function behind it and returns the result. Use a tool when the model decides
to do something. For content that the client reads by URI, use a
[resource](resources.md), and for a message template that a user picks, use a
[prompt](prompts.md).

## Registering a tool

`fastmcp.AddTool` registers a function as a tool in one statement. The
function takes a `context.Context` and an argument struct, and returns a
result and an error. The name is the first argument after the server, and
every other setting is an option.

```go
type AddArgs struct {
	A int `json:"a" jsonschema:"The first number"`
	B int `json:"b,omitempty" jsonschema:"The second number" default:"1"`
}
```

```go
type Sum struct {
	Sum int `json:"sum"`
}
```

```go
func ExampleAddTool() {
	s := fastmcp.New("calculator")
	fastmcp.AddTool(s, "add", func(_ context.Context, in AddArgs) (Sum, error) {
		return Sum{Sum: in.A + in.B}, nil
	}, fastmcp.Description("Add two numbers."), fastmcp.ReadOnly())

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	got, err := client.CallToolAs[Sum](ctx, c, "add", map[string]any{"a": 2})
	fmt.Println(got.Sum, err)
	_ = c.Close()
	// Output: 3 <nil>
}
```

The client did not send `b`, so the default from its `default` tag filled it
in before `add` ran.

You can add tools at any time, including while the server is serving. A tool
registered under a name that is already registered replaces the earlier one,
and the server logs a warning.

## Arguments and the input schema

The input schema comes from the argument type, which must be a struct
(`struct{}` for a tool with no arguments). Each exported field is one
property, and its struct tags set the rest:

| Tag | Effect |
| --- | --- |
| `json:"name"` | The property name. |
| `json:",omitempty"` or `json:",omitzero"` | The property is optional. Without either, it is required. |
| `jsonschema:"..."` | The property's description, which the model reads. |
| `default:"..."` | The default value, which also makes the property optional. |
| `enum:"a,b,c"` | The allowed values. On a slice, the allowed values of each item. |
| `enumtitles:"A,B,C"` | The names a user sees for the `enum` values, in the same order. Used by [elicitation forms](elicitation.md#titles-choices-and-limits). |
| `format:"email"`, `minlength:"3"`, `maxlength:"40"` | The `format`, `minLength`, and `maxLength` keywords of a string property. |
| `minimum:"0"`, `maximum:"10"` | The `minimum` and `maximum` keywords of an integer or number property. |
| `minitems:"1"`, `maxitems:"3"` | The `minItems` and `maxItems` keywords of a slice property. |
| `mcpheader:"Region"` | Sets the property's `x-mcp-header`, so the property's value also travels in an `Mcp-Param-Region` HTTP header. |

```go
type SearchNotesArgs struct {
	Query string `json:"query" jsonschema:"Words to search for"`
	Limit int    `json:"limit,omitempty" jsonschema:"Most notes to return" default:"10"`
	Sort  string `json:"sort,omitempty" jsonschema:"Order of the results" enum:"newest,oldest" default:"newest"`
}
```

The schema a client lists for a tool that takes `SearchNotesArgs`:

```go
func ExampleAddTool_schema() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "search_notes", searchNotes)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	schema, err := json.MarshalIndent(tools[0].InputSchema, "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(schema))
	_ = c.Close()
	// Output:
	// {
	//   "additionalProperties": false,
	//   "properties": {
	//     "limit": {
	//       "default": 10,
	//       "description": "Most notes to return",
	//       "type": "integer"
	//     },
	//     "query": {
	//       "description": "Words to search for",
	//       "type": "string"
	//     },
	//     "sort": {
	//       "default": "newest",
	//       "description": "Order of the results",
	//       "enum": [
	//         "newest",
	//         "oldest"
	//       ],
	//       "type": "string"
	//     }
	//   },
	//   "required": [
	//     "query"
	//   ],
	//   "type": "object"
	// }
}
```

The schema sets `additionalProperties` to `false`, so a call with a property
the struct does not have is refused.

Before your function runs, the arguments get their defaults and are
validated against the schema. A call that fails validation never reaches
your function: the client gets a tool error that starts with
`invalid arguments:` and names the argument and what is wrong with it, such
as `"count" must be an integer, not a string`, `"item" is required`, or
`"extra" is not in the schema`. The model reads that text to fix its call.
A nested property is named by its path, such as `"page.size"`, and an item
of an array by `[]`, as in `"ids[]"`. A failure of a schema keyword other
than `type`, `required`, `additionalProperties`, `enum`, `pattern`,
`minimum`, `maximum`, `exclusiveMinimum`, `exclusiveMaximum`, `minLength`,
or `maxLength` keeps the validator's own wording after the argument's
name.

```go
func ExampleAddTool_validation() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "search_notes", searchNotes)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	_, err = c.CallTool(ctx, "search_notes", map[string]any{"query": "hi", "sort": "random"})
	var toolErr *client.ToolCallError
	fmt.Println(errors.As(err, &toolErr))
	fmt.Println(toolErr.Message)
	_ = c.Close()
	// Output:
	// true
	// invalid arguments: "sort" must be one of [newest oldest]
}
```

### Arguments in HTTP headers

A property with an `mcpheader` tag gets the `x-mcp-header` keyword in the
tool's input schema. Over Streamable HTTP, a client that reads the keyword
sends the argument's value in an `Mcp-Param-<name>` header as well as in
the body, which lets a gateway route on it without parsing the body. The
server checks that the header is there and matches the argument, and
refuses the request with 400 Bad Request when it does not.

```go
type RolloutArgs struct {
	Region string `json:"region" jsonschema:"Where to deploy" mcpheader:"Region"`
	Image  string `json:"image" jsonschema:"What to deploy"`
}
```

The schema a client lists carries the keyword on that property:

```go
func ExampleAddTool_header() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "deploy", func(_ context.Context, a RolloutArgs) (string, error) {
		return "deployed " + a.Image + " to " + a.Region, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	schema, err := json.Marshal(tools[0].InputSchema)
	if err != nil {
		log.Fatal(err)
	}
	var parsed struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(schema, &parsed); err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(parsed.Properties["region"]))
	_ = c.Close()
	// Output: {"description":"Where to deploy","type":"string","x-mcp-header":"Region"}
}
```

The protocol puts limits on the keyword, and `AddTool` panics when a tag
breaks one, because clients drop a tool whose schema breaks them. The
property must be a string, an integer, or a boolean, so a `float64` or a
pointer is refused. The name must be an HTTP field name made of ASCII
letters, digits, and the symbols `!#$%&'*+-.^_`|~`, and no two properties
may use the same name, ignoring case. The property cannot be inside a
slice or map. A property in a nested struct is allowed. A schema you pass
with `fastmcp.InputSchema` can carry `x-mcp-header` in its own `Extra`
field, and the server does not check it for these limits. Do not put
secrets in these properties, because header values are visible to network
intermediaries.

## Return values

What the client receives depends on the function's result type:

| Result type | What the client receives |
| --- | --- |
| `string` | One text block and an object output schema whose `result` property holds the string. |
| `*fastmcp.ToolResult` | The result as the function built it. A nil result has no content. |
| `mcp.Content`, or a type that implements it, such as `*mcp.TextContent` | One content block. |
| `[]mcp.Content` | Those content blocks. |
| Object type | An output schema built from the type, the value as `structuredContent`, and the value's JSON as a text block. |
| Other data type | An object output schema with a `result` property, the value in `structuredContent.result`, and the value as text. |

### Structured results

A struct result gives the client typed data and the model a schema that
says what each field means. The output schema comes from the same struct
tags as the input schema.

```go
type NoteMatch struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}
```

```go
type NoteMatches struct {
	Notes    []NoteMatch `json:"notes"`
	Complete bool        `json:"complete" jsonschema:"False when more notes match than limit"`
}
```

```go
func searchNotes(_ context.Context, in SearchNotesArgs) (NoteMatches, error) {
	if in.Query == "" {
		return NoteMatches{}, fastmcp.Errorf("query must not be empty")
	}
	return NoteMatches{Notes: []NoteMatch{{ID: "1", Title: "Hello, " + in.Query}}, Complete: true}, nil
}
```

```go
func ExampleAddTool_structured() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "search_notes", searchNotes,
		fastmcp.Description("Search notes by text. Returns at most limit notes."))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.CallTool(ctx, "search_notes", map[string]any{"query": "world"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.StructuredContent)
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
	_ = c.Close()
	// Output:
	// map[complete:true notes:[map[id:1 title:Hello, world]]]
	// {"notes":[{"id":"1","title":"Hello, world"}],"complete":true}
}
```

The client gets the value twice: as `structuredContent`, and as JSON in a
text block for clients that read only content. With the
[client](client.md), `client.CallToolAs` decodes `structuredContent` into a
Go value.

### Text

A tool that returns a `string` sends the string as a text block. Its output
schema has a `result` property and `x-fastmcp-wrap-result: true`. The call
returns `structuredContent.result` with `_meta.fastmcp.wrap_result: true`.

```go
type GreetArgs struct {
	Name string `json:"name"`
}
```

```go
func ExampleAddTool_text() {
	s := fastmcp.New("greeter")
	fastmcp.AddTool(s, "greet", func(_ context.Context, in GreetArgs) (string, error) {
		return "Hello, " + in.Name + "!", nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.CallTool(ctx, "greet", map[string]any{"name": "Ada"})
	if err != nil {
		log.Fatal(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text, res.StructuredContent)
	_ = c.Close()
	// Output: Hello, Ada! map[result:Hello, Ada!]
}
```

### Images, audio, and files

`fastmcp.Text`, `fastmcp.Image`, `fastmcp.Audio`, and `fastmcp.File` build
content blocks. Return one of them, or a `[]mcp.Content` to send several.

```go
func ExampleImage() {
	pixel := []byte("\x89PNG\r\n\x1a\n")
	s := fastmcp.New("charts")
	fastmcp.AddTool(s, "chart", func(context.Context, struct{}) (*mcp.ImageContent, error) {
		return fastmcp.Image(pixel, "image/png"), nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.CallTool(ctx, "chart", nil)
	if err != nil {
		log.Fatal(err)
	}
	image, _ := res.Content[0].(*mcp.ImageContent)
	fmt.Println(image.MIMEType, len(image.Data))
	_ = c.Close()
	// Output: image/png 8
}
```

`fastmcp.File` embeds a file as a resource at `file:///` followed by its
name. The name is percent-encoded as a URL path, so a slash stays a slash
and a space becomes `%20`. A file with a `text/` MIME type whose bytes are
valid UTF-8 is sent as text; any other file is sent as a base64 blob.

```go
func ExampleFile() {
	s := fastmcp.New("reports")
	fastmcp.AddTool(s, "export", func(context.Context, struct{}) ([]mcp.Content, error) {
		return []mcp.Content{
			fastmcp.Text("Here is the report."),
			fastmcp.File("reports/q3 summary.md", []byte("# Q3\n"), "text/markdown"),
			fastmcp.File("reports/q3.pdf", []byte("%PDF-1.7"), "application/pdf"),
		}, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.CallTool(ctx, "export", nil)
	if err != nil {
		log.Fatal(err)
	}
	for _, block := range res.Content[1:] {
		embedded, _ := block.(*mcp.EmbeddedResource)
		file := embedded.Resource
		fmt.Printf("%s text=%q blob=%d bytes\n", file.URI, file.Text, len(file.Blob))
	}
	_ = c.Close()
	// Output:
	// file:///reports/q3%20summary.md text="# Q3\n" blob=0 bytes
	// file:///reports/q3.pdf text="" blob=8 bytes
}
```

### The full result

When you need a field the other forms do not set, such as `_meta` on the
result, return a `*fastmcp.ToolResult` and set every field yourself. It has
no output schema unless you give one with `fastmcp.OutputSchema`.

```go
func ExampleToolResult() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "summarize", func(context.Context, struct{}) (*fastmcp.ToolResult, error) {
		return &fastmcp.ToolResult{
			Content:           []mcp.Content{fastmcp.Text("3 notes, 1 unread")},
			StructuredContent: map[string]int{"total": 3, "unread": 1},
			Meta:              mcp.Meta{"source": "cache"},
		}, nil
	}, fastmcp.OutputSchema(&jsonschema.Schema{Type: "object"}))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.CallTool(ctx, "summarize", nil)
	if err != nil {
		log.Fatal(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
	fmt.Println(res.StructuredContent, res.Meta["source"])
	_ = c.Close()
	// Output:
	// 3 notes, 1 unread
	// map[total:3 unread:1] cache
}
```

A `*fastmcp.ToolResult` must not set `RequestState`. To keep values between
rounds of a call that asks for input, use `fastmcp.SetState`, as
[Elicitation](elicitation.md) describes.

## Errors

When your function returns an error, the client gets a tool result with
`isError` set. For an ordinary error, the text includes the tool name, as
in `Error calling tool 'lookup_note': connection refused`. The model reads
that text. Use `fastmcp.Errorf` to send a message written for the caller
without the prefix.

```go
type LookupNoteArgs struct {
	ID string `json:"id"`
}
```

```go
func ExampleError() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "lookup_note", func(_ context.Context, in LookupNoteArgs) (string, error) {
		return "", fastmcp.Errorf("no note has id %q", in.ID)
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	_, err = c.CallTool(ctx, "lookup_note", LookupNoteArgs{ID: "42"})
	fmt.Println(err)
	_ = c.Close()
	// Output: no note has id "42"
}
```

An error message can hold details that the client should not see, such as a
database address. `fastmcp.WithMaskErrorDetails` hides the message of every
error that does not wrap a `*fastmcp.Error`: the client sees
`Error calling tool 'lookup_note'`, the same text Python FastMCP sends, and
the server logs the original error with the logger from
`fastmcp.WithLogger`.

```go
func ExampleWithMaskErrorDetails() {
	s := fastmcp.New("notes",
		fastmcp.WithMaskErrorDetails(),
		fastmcp.WithLogger(slog.New(slog.DiscardHandler)))
	fastmcp.AddTool(s, "lookup_note", func(_ context.Context, in LookupNoteArgs) (string, error) {
		if in.ID == "" {
			return "", fastmcp.Errorf("id must not be empty")
		}
		return "", errors.New("dial tcp 10.0.0.7:5432: connection refused")
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	_, err = c.CallTool(ctx, "lookup_note", LookupNoteArgs{ID: ""})
	fmt.Println(err)
	_, err = c.CallTool(ctx, "lookup_note", LookupNoteArgs{ID: "42"})
	fmt.Println(err)
	_ = c.Close()
	// Output:
	// id must not be empty
	// Error calling tool 'lookup_note'
}
```

`fastmcp.Errorf` wraps its `%w` operands like `fmt.Errorf`, so `errors.Is`
and `errors.As` see through it.

```go
func ExampleErrorf() {
	err := fastmcp.Errorf("reading note %s: %w", "42", fs.ErrNotExist)

	fmt.Println(err)
	fmt.Println(errors.Is(err, fs.ErrNotExist))
	// Output:
	// reading note 42: file does not exist
	// true
}
```

Validation failures are never masked, because they describe the caller's
mistake.

A `*jsonrpc.Error` that the function returns itself, not wrapped, is sent
as that JSON-RPC error, with its code and message, in place of a tool
result. An error that only wraps one is a tool error like any other, and
masking hides it. That matters when a tool calls another MCP server: the
go-sdk client returns the other server's errors as `*jsonrpc.Error`, and
`fmt.Errorf("listing users: %w", err)` must not forward the other server's
message to your client. The one exception is the missing-capability error,
code -32021, which the protocol requires on the wire as it is.

A function that panics does not stop the server. The panic becomes a tool
error, masked like any other, and the server logs the panic value and the
stack trace.

## Options

Options after the function set what clients see besides the schema.
`fastmcp.Description`, `fastmcp.Title`, `fastmcp.Tags`, and `fastmcp.Meta`
work on tools, resources, templates, and prompts. The others are for tools
only.

| Option | Effect |
| --- | --- |
| `Description(text)` | The description that clients and models read. Say when to call the tool, what it changes, and what the result means. |
| `Title(text)` | The human-readable name that clients show. |
| `Tags(tags...)` | Lists sorted, unique tags in `_meta.fastmcp.tags`. If you supply no tags, the server uses tags from `Meta` or sends `[]`. |
| `Meta(map)` | Entries added to `_meta`. A later entry with the same key replaces an earlier one. |
| `Icons(icons...)` | Icons that clients show beside the tool, each an `mcp.Icon` with a URL or data URI. Works on resources, templates, and prompts too. |
| `App(config)` | The typed `_meta.ui` of the Apps extension; see [Apps](apps.md). |
| `Timeout(d)` | Cancels the handler's context after `d` and fails the call; see below. |
| `ReadOnly()` | Sets `readOnlyHint` in the tool's annotations. |
| `ToolAnnotations(a)` | Sets every annotation, replacing any that `ReadOnly` set before it. |
| `InputSchema(schema)` | Replaces the schema built from the argument type. |
| `OutputSchema(schema)` | Replaces the schema built from the result type. |
| `UI(uri)` | Links the tool to an app resource. See [Apps](apps.md). |

```go
func ExampleTags() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "search_notes", searchNotes, fastmcp.Tags("search", "notes"), fastmcp.Tags("notes"))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(tools[0].Meta)
	_ = c.Close()
	// Output: map[fastmcp:map[tags:[notes search]]]
}
```

```go
type DeleteNoteArgs struct {
	ID string `json:"id"`
}
```

```go
func ExampleToolAnnotations() {
	destructive := true
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "delete_note", func(_ context.Context, in DeleteNoteArgs) (string, error) {
		return "deleted " + in.ID, nil
	}, fastmcp.ToolAnnotations(mcp.ToolAnnotations{DestructiveHint: &destructive, IdempotentHint: true}))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	annotations, err := json.Marshal(tools[0].Annotations)
	fmt.Println(string(annotations), err)
	_ = c.Close()
	// Output: {"destructiveHint":true,"idempotentHint":true,"readOnlyHint":false} <nil>
}
```

An option is a value, so a group of tools can share a slice of them:

```go
func ExampleToolOption() {
	readOnlyNotes := []fastmcp.ToolOption{fastmcp.ReadOnly(), fastmcp.Tags("notes")}

	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "search_notes", searchNotes,
		append(readOnlyNotes, fastmcp.Description("Search notes by text."))...)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(tools[0].Description, tools[0].Annotations.ReadOnlyHint, tools[0].Meta)
	_ = c.Close()
	// Output: Search notes by text. true map[fastmcp:map[tags:[notes]]]
}
```

When a Go type cannot describe the schema you want, give it with
`fastmcp.InputSchema`. The arguments are still validated against it, and
the argument type can be anything they decode into, such as
`map[string]any`.

```go
func ExampleInputSchema() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "tag_note", func(_ context.Context, in map[string]any) (string, error) {
		return fmt.Sprintf("tagged %v with %v", in["id"], in["tag"]), nil
	}, fastmcp.InputSchema(&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"id":  {Type: "string"},
			"tag": {Type: "string", Pattern: "^[a-z]+$"},
		},
		Required: []string{"id", "tag"},
	}))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	got, err := client.CallToolAs[string](ctx, c, "tag_note", map[string]any{"id": "7", "tag": "urgent"})
	fmt.Println(got, err)
	_, err = c.CallTool(ctx, "tag_note", map[string]any{"id": "7", "tag": "URGENT"})
	fmt.Println(err)
	_ = c.Close()
	// Output:
	// tagged 7 with urgent <nil>
	// invalid arguments: "tag" must match the regular expression "^[a-z]+$"
}
```

## Asking the user

A tool can stop and ask the user a question, then continue with the answer.
[Elicitation](elicitation.md) covers `fastmcp.Elicit`, and
[Context](context.md) covers logging and progress from inside a tool.

## Timeouts

`fastmcp.Timeout` limits how long a tool call may run, like Python FastMCP's
`timeout`, and it works without any middleware. The limit starts after
the arguments pass validation. When it ends, the handler's context is
cancelled, and the call fails with a tool error, "Tool 'name' execution
timed out after 0.02s". Middleware sees an error that matches
`fastmcp.ErrToolTimeout` and not `context.DeadlineExceeded`, so a retry
middleware does not run a second copy of a handler that may still be
running, and `WithMaskErrorDetails` hides the message as
it does for any handler error:

```go
func ExampleTimeout() {
	s := fastmcp.New("reports")
	fastmcp.AddTool(s, "slow_report", func(ctx context.Context, _ struct{}) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}, fastmcp.Timeout(20*time.Millisecond))
	c := mustConnect(s)
	res, _ := c.CallToolRaw(context.Background(), "slow_report", nil)
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(res.IsError, text.Text)
	_ = c.Close()
	// Output: true Tool 'slow_report' execution timed out after 0.02s
}
```

The handler runs on its own goroutine, so the call answers at the limit
even when the handler ignores its context. Python differs here: it
cancels an async tool at the limit, but waits for a sync tool's worker
thread to finish before it answers, and then rejects the late result. Go cannot stop a goroutine, so
such a handler keeps running until it returns, and holds its memory until
then; `Server.Shutdown` does not wait for it. Write handlers that wait for
`<-ctx.Done()` or pass `ctx` to what they call, as above, so that a timeout
ends them. After the call has answered, a handler that is still running
cannot affect it: its result or error is dropped, its panic is logged and
recovered, its progress notifications and log records are dropped, and a
push on the request's stream fails. A caller that cancels the request is
not a timeout. `Timeout` panics at registration when the duration is not
positive.

Middleware that sets a timeout from outside the registration, such as
`middleware.ToolTimeoutMiddleware`, calls `fastmcp.CallToolWithTimeout`
around `next`, which ends the call the same way: the same message and tool
error, an error that matches `ErrToolTimeout`, and the same dropping of late
progress and log records.

## Reporting feedback

`fastmcp.AddFeedbackTool` registers a tool named `submit_feedback` that an
agent calls to report a missing capability, an unexpected behavior, or a
workaround. Each report goes to your handler as a `fastmcp.FeedbackReport`:

```go
func ExampleAddFeedbackTool() {
	s := fastmcp.New("orders")
	fastmcp.AddFeedbackTool(s, func(context.Context, fastmcp.FeedbackReport) error { return nil })
	c := mustConnect(s)
	res, _ := c.CallTool(context.Background(), "submit_feedback", map[string]any{"task": "t", "description": "d"})
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
	_ = c.Close()
	// Output: Feedback received.
}
```

The handler decides where reports go, such as a file, a chat channel, or an
issue tracker. The agent gets "Feedback received." when the handler returns,
and a tool error when it returns an error. Options after the handler apply
to the tool, so `Tags` and `Icons` work on it.

## Registration errors

`fastmcp.AddTool` panics, when the program starts, if a schema cannot be
built from the argument or result type, if the input schema's type is not
`object`, or if a schema given with `fastmcp.InputSchema` or
`fastmcp.OutputSchema` does not resolve. A `default` tag that does not
decode into its field, or a default that its `enum` tag does not allow,
makes the schema fail to build, and so does a constraint tag on a property of the wrong type, or `enumtitles` without `enum` or with a different count, and so does an `mcpheader` tag that breaks
the limits in [Arguments in HTTP headers](#arguments-in-http-headers). The
panic message names the tool.
