---
title: Resources
description: Serve content that clients read by URI, from fixed resources and URI templates.
---

A resource is content that a client reads by URI: a settings file, a
document, a record in a database. A tool is something the model calls to do
work; a resource is something the client fetches, often because the user
attached it to a conversation or the host application loaded it as context.
Use a resource when the content has a stable address and reading it changes
nothing.

FastMCP for Go has two kinds. A fixed resource has one URI, such as
`config://settings`. A resource template, such as `note://{id}`, covers a
family of URIs and passes the parts of the URI to your function.

## Fixed resources

`fastmcp.AddResource` registers a function that returns the resource's
contents. The URI is also the resource's name.

```go
func ExampleAddResource() {
	s := fastmcp.New("notes")
	fastmcp.AddResource(s, "notes://readme", func(context.Context) (string, error) {
		return "Notes are plain text, one file per note.", nil
	}, fastmcp.Description("How notes are stored."))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.ReadResource(ctx, "notes://readme")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Contents[0].MIMEType)
	fmt.Println(res.Contents[0].Text)
	_ = c.Close()
	// Output:
	// text/plain
	// Notes are plain text, one file per note.
}
```

A resource registered at a URI that is already registered replaces the
earlier one, and the server logs a warning.

## Return values

The function's result type decides what the client reads:

| Result type | Contents | Default MIME type |
| --- | --- | --- |
| `string` | Text. | `text/plain` |
| `[]byte` | A blob, sent as base64. | `application/octet-stream` |
| `*fastmcp.ResourceResult` | The result as the function built it. | None |
| Any other type | The value's JSON, as text. | `application/json` |

`fastmcp.MIMEType` replaces the default MIME type.

```go
type ConfigSettings struct {
	Theme    string `json:"theme"`
	PageSize int    `json:"page_size"`
}
```

```go
func ExampleAddResource_json() {
	s := fastmcp.New("notes")
	fastmcp.AddResource(s, "config://settings", func(context.Context) (ConfigSettings, error) {
		return ConfigSettings{Theme: "dark", PageSize: 20}, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.ReadResource(ctx, "config://settings")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Contents[0].MIMEType)
	fmt.Println(res.Contents[0].Text)
	_ = c.Close()
	// Output:
	// application/json
	// {"theme":"dark","page_size":20}
}
```

```go
func ExampleAddResource_bytes() {
	s := fastmcp.New("notes")
	fastmcp.AddResource(s, "files://logo.png", func(context.Context) ([]byte, error) {
		return []byte("\x89PNG\r\n\x1a\n"), nil
	}, fastmcp.MIMEType("image/png"))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.ReadResource(ctx, "files://logo.png")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Contents[0].MIMEType, len(res.Contents[0].Blob))
	_ = c.Close()
	// Output: image/png 8
}
```

Return a `*fastmcp.ResourceResult` to send more than one item of contents,
or to set fields the other forms do not. It must not set `RequestState`;
use `fastmcp.SetState` to keep values between rounds, as
[Elicitation](elicitation.md) describes.

```go
func ExampleResourceResult() {
	s := fastmcp.New("notes")
	fastmcp.AddResource(s, "config://all", func(context.Context) (*fastmcp.ResourceResult, error) {
		return &fastmcp.ResourceResult{Contents: []*mcp.ResourceContents{
			{URI: "config://all", MIMEType: "application/json", Text: `{"theme":"dark"}`},
			{URI: "config://all", MIMEType: "text/plain", Text: "theme = dark"},
		}}, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.ReadResource(ctx, "config://all")
	if err != nil {
		log.Fatal(err)
	}
	for _, contents := range res.Contents {
		fmt.Println(contents.MIMEType, contents.Text)
	}
	_ = c.Close()
	// Output:
	// application/json {"theme":"dark"}
	// text/plain theme = dark
}
```

## What clients list

`fastmcp.Title` and `fastmcp.Description` set what a client shows for the
resource, and the MIME type is listed too, so a client knows what it will
get before it reads.

```go
func ExampleAddResource_list() {
	s := fastmcp.New("notes")
	fastmcp.AddResource(s, "config://settings", func(context.Context) (ConfigSettings, error) {
		return ConfigSettings{Theme: "dark"}, nil
	}, fastmcp.Title("Settings"), fastmcp.Description("The user's display settings."))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	resources, err := c.ListResources(ctx)
	if err != nil {
		log.Fatal(err)
	}
	r := resources[0]
	fmt.Println(r.URI, r.Name, r.Title, r.MIMEType)
	fmt.Println(r.Description)
	_ = c.Close()
	// Output:
	// config://settings config://settings Settings application/json
	// The user's display settings.
}
```

`fastmcp.MIMEType` and `fastmcp.ExemptParams` are resource options.
`fastmcp.Description`, `fastmcp.Title`, `fastmcp.Tags`, and `fastmcp.Meta`
work on resources too, so a slice of `fastmcp.ResourceOption` can hold
both kinds:

```go
func ExampleResourceOption() {
	markdown := []fastmcp.ResourceOption{fastmcp.MIMEType("text/markdown"), fastmcp.Tags("docs")}

	s := fastmcp.New("notes")
	fastmcp.AddResource(s, "docs://intro", func(context.Context) (string, error) {
		return "# Intro\n", nil
	}, markdown...)
	fastmcp.AddResource(s, "docs://usage", func(context.Context) (string, error) {
		return "# Usage\n", nil
	}, markdown...)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	resources, err := c.ListResources(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, r := range resources {
		fmt.Println(r.URI, r.MIMEType, r.Meta)
	}
	_ = c.Close()
	// Output:
	// docs://intro text/markdown map[fastmcp:map[tags:[docs]]]
	// docs://usage text/markdown map[fastmcp:map[tags:[docs]]]
}
```

## Resource templates

`fastmcp.AddResourceTemplate` registers a template. Each variable in the
template binds to the field of the parameter struct whose `json` name it
is, and its value is percent-decoded before your function sees it. A
string field takes the value as it is; any other field decodes it as JSON,
so `7` becomes the number 7 in an `int` field.

```go
type NoteRef struct {
	ID string `json:"id"`
}
```

```go
func ExampleAddResourceTemplate() {
	s := fastmcp.New("notes")
	fastmcp.AddResourceTemplate(s, "note://{id}", func(_ context.Context, p NoteRef) (string, error) {
		return "# Note " + p.ID + "\n", nil
	}, fastmcp.MIMEType("text/markdown"), fastmcp.Description("One note, by id."))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	templates, err := c.ListResourceTemplates(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(templates[0].URITemplate, templates[0].MIMEType)
	res, err := c.ReadResource(ctx, "note://7")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Print(res.Contents[0].Text)
	_ = c.Close()
	// Output:
	// note://{id} text/markdown
	// # Note 7
}
```

A template may use two kinds of variable:

| Variable | Matches |
| --- | --- |
| `{name}` | One path segment, with no slash. |
| `{name*}` | One or more segments, with the slashes between them. |

A name may have letters, digits, underscores, hyphens, and dot-separated
segments such as `pet.id`. Clients list the template exactly as you wrote
it.

As in Python FastMCP, the query and the fragment of a URI are not part of
the match unless the template writes a literal `?` or `#`, and a value may
hold any character but a slash, including spaces and non-ASCII letters:

```go
type GitRef struct {
	Ref string `json:"git-ref"`
}
```

```go
func ExampleAddResourceTemplate_matching() {
	s := fastmcp.New("repo")
	fastmcp.AddResourceTemplate(s, "git://{git-ref}", func(_ context.Context, p GitRef) (string, error) {
		return "ref " + p.Ref, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	for _, uri := range []string{"git://main", "git://main?depth=1#top", "git://café"} {
		res, err := c.ReadResource(ctx, uri)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(res.Contents[0].Text)
	}
	_ = c.Close()
	// Output:
	// ref main
	// ref main
	// ref café
}
```

A read goes to the fixed resource at its URI when there is one. Otherwise
it goes to the first template, in the order you registered them, that
matches the URI and whose values pass the screen below.

When a visibility rule disables that template and no other local route
answers, a mounted server can answer through an enabled template with
the same URI pattern and version. When a mount lists several matching
templates or a fixed resource at the URI, it cannot stand in. The mount
runs its own checks. A component auth denial prevents this fallback.
Resource updates follow the same selection. Completion uses the visible
local version's function or the server-wide handler if present.

```go
type FilePath struct {
	Path string `json:"path"`
}
```

```go
func ExampleAddResourceTemplate_path() {
	s := fastmcp.New("files")
	fastmcp.AddResourceTemplate(s, "files://{path*}", func(_ context.Context, p FilePath) (string, error) {
		return "contents of " + p.Path, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	templates, err := c.ListResourceTemplates(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(templates[0].URITemplate)
	res, err := c.ReadResource(ctx, "files://guides/getting%20started.md")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Contents[0].Text)
	_, err = c.ReadResource(ctx, "files://guides/../../etc/passwd")
	fmt.Println(err)
	_ = c.Close()
	// Output:
	// files://{path*}
	// contents of guides/getting started.md
	// calling "resources/read": Resource not found: 'files://guides/../../etc/passwd'
}
```

### Completing parameters

`fastmcp.Complete` also completes a template's variables, so a client can
suggest values as the user fills in a URI. The reference a client sends is
the template as it was registered, and the function receives the values of
the other variables that the user has already chosen:

```go
func ExampleCompleteOption() {
	s := fastmcp.New("repos")
	repos := map[string][]string{"prefecthq": {"fastmcp", "prefect"}, "python": {"cpython"}}
	fastmcp.AddResourceTemplate(s, "github://{owner}/{repo}", func(context.Context, struct {
		Owner string `json:"owner"`
		Repo  string `json:"repo"`
	},
	) (string, error) {
		return "README", nil
	}, fastmcp.Complete("repo", func(_ context.Context, _ string, resolved map[string]string) ([]string, error) {
		// The owner the user already chose narrows the repositories.
		return repos[resolved["owner"]], nil
	}))

	c, err := client.Connect(context.Background(), s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	ref := &mcp.CompleteReference{Type: "ref/resource", URI: "github://{owner}/{repo}"}
	res, err := c.Complete(context.Background(), ref, "repo", "", map[string]string{"owner": "prefecthq"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Completion.Values)
	_ = c.Close()
	// Output: [fastmcp prefect]
}
```

[Prompts](prompts.md#completion) describes the server-wide handler and the
100-value limit, which apply here too. `Complete` on a fixed resource
panics, because a fixed resource has no parameters.

### The path traversal screen

The last read in that example was refused. A template variable often ends
up in a file path or a query, so FastMCP refuses a value that:

- contains a `..` segment that climbs above where the value starts,
- starts with `/` or `\`,
- names a drive, such as `C:`, or
- contains a NUL byte.

The screen also checks a field that decodes from JSON, such as a
`[]string`, after decoding: a value like `["..","..","etc"]` is refused
when any string inside it would be. A refused value makes the template not
match. When no later template matches either, the client gets the
resource-not-found error, and your function does not run. When a variable is meant to hold such a value, `fastmcp.ExemptParams`
turns the screen off for it:

```go
type HostPath struct {
	Path string `json:"path"`
}
```

```go
func ExampleExemptParams() {
	s := fastmcp.New("files")
	fastmcp.AddResourceTemplate(s, "host://{path*}", func(_ context.Context, p HostPath) (string, error) {
		return "reading " + p.Path, nil
	}, fastmcp.ExemptParams("path"))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.ReadResource(ctx, "host:///etc/hosts")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Contents[0].Text)
	_ = c.Close()
	// Output: reading /etc/hosts
}
```

## Metadata

Resources and templates take the options every component takes, plus
three of their own:

| Option | Effect |
| --- | --- |
| `Icons(icons...)` | Icons that clients show beside the resource. |
| `ResourceAnnotations(a)` | An `mcp.Annotations`: who the resource is for, how important it is, and when it last changed. |
| `Size(bytes)` | The size of the contents in bytes, which a host can show or use to estimate context. Fixed resources only. |
| `CacheHint(ttl, scope)` | How long a client may keep each read, and who may keep it. It replaces the server's `WithCache` default for this resource. |

```go
func ExampleCacheHint() {
	s := fastmcp.New("notes")
	fastmcp.AddResource(s, "notes://readme", func(context.Context) (string, error) { return "hi", nil },
		fastmcp.CacheHint(30*time.Second, "private"))
	c := mustConnect(s)
	res, _ := c.ReadResource(context.Background(), "notes://readme")
	fmt.Println(res.TTLMs, res.CacheScope)
	_ = c.Close()
	// Output: 30000 private
}
```

A handler that returns an `*mcp.ReadResourceResult` can set `TTLMs` or
`CacheScope` on it, which replaces the hint for that read. A TTL of zero
with no scope counts as not set, so set the scope to ask for zero.

## Files and directories

`fastmcp.AddFileResource` serves a file by absolute path, read on every read:

```go
func ExampleAddFileResource() {
	dir, _ := os.MkdirTemp("", "notes")
	defer func() { _ = os.RemoveAll(dir) }()
	_ = os.WriteFile(filepath.Join(dir, "readme.txt"), []byte("Notes live here."), 0o600)

	s := fastmcp.New("notes")
	fastmcp.AddFileResource(s, "notes://readme", filepath.Join(dir, "readme.txt"))
	c := mustConnect(s)
	res, _ := c.ReadResource(context.Background(), "notes://readme")
	fmt.Println(res.Contents[0].Text)
	_ = c.Close()
	// Output: Notes live here.
}
```

The MIME type is `text/plain` unless `MIMEType` says otherwise. A file with
a `text/*`, JSON, XML, or JavaScript type is sent as text, and any other
file as a blob. A text file whose bytes are not UTF-8 fails the read, as in
Python. A file that cannot be read fails the read with a message that names
the file and not the cause, which the server logs. The message carries the
absolute path to every client, as Python's does, and `WithMaskErrorDetails`
does not hide it.

`fastmcp.AddDirectoryResource` serves the list of files in a directory as
JSON. A `fastmcp.DirectoryListing` chooses whether to descend into
subdirectories and which files to keep, by a `path.Match` pattern:

```go
func ExampleAddDirectoryResource() {
	dir, _ := os.MkdirTemp("", "notes")
	defer func() { _ = os.RemoveAll(dir) }()
	_ = os.WriteFile(filepath.Join(dir, "a.md"), nil, 0o600)
	_ = os.WriteFile(filepath.Join(dir, "b.txt"), nil, 0o600)

	s := fastmcp.New("notes")
	fastmcp.AddDirectoryResource(s, "notes://files", dir, fastmcp.DirectoryListing{Pattern: "*.md"})
	c := mustConnect(s)
	res, _ := c.ReadResource(context.Background(), "notes://files")
	fmt.Println(res.Contents[0].Text)
	_ = c.Close()
	// Output:
	// {
	//   "files": [
	//     "a.md"
	//   ]
	// }
}
```

Names are relative to the directory, sorted, and use forward slashes. With
`Recursive`, a pattern matches the end of a path, so `*.md` keeps Markdown
files at any depth, and a subdirectory that cannot be read is skipped. The pattern has no `**`.

## Errors

A function that returns an error wrapping `fastmcp.ErrNotFound` answers the
read with the protocol's resource-not-found error. As with an unknown or
hidden resource, the message names the requested URI and `data.uri`
contains that same URI. Use it when the URI is well formed but names
nothing.

```go
type ConfigKey struct {
	Key string `json:"key"`
}
```

```go
func ExampleErrNotFound() {
	settings := map[string]string{"theme": "dark"}

	s := fastmcp.New("notes")
	fastmcp.AddResourceTemplate(s, "config://{key}", func(_ context.Context, p ConfigKey) (string, error) {
		value, ok := settings[p.Key]
		if !ok {
			return "", fmt.Errorf("setting %q: %w", p.Key, fastmcp.ErrNotFound)
		}
		return value, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	_, err = c.ReadResource(ctx, "config://language")
	fmt.Println(err)
	_ = c.Close()
	// Output: calling "resources/read": Resource not found: 'config://language'
}
```

Any other error is a JSON-RPC error with the error's message.
`fastmcp.WithMaskErrorDetails` hides that message unless the error wraps a
`*fastmcp.Error`, as for [tools](tools.md#errors); the client then sees
`Error reading resource '<uri>'`. `fastmcp.ErrNotFound` is never masked. A
function that panics gives a JSON-RPC internal error, masked the same way,
and the server logs the panic and its stack trace.

## Registration errors

`fastmcp.AddResourceTemplate` panics when the program starts if the
template:

- uses any other RFC 6570 expression, such as `{+name}` or `{?a,b}`,
- names a variable twice,
- has a variable with no field in the parameter struct, or a field with no
  variable, or
- is registered with `fastmcp.ExemptParams` naming a variable it does not
  have.

A template registered under a template string that is already registered
replaces the earlier one, and the server logs a warning.
