---
title: Apps
description: Link a tool to an HTML page that an MCP Apps host shows alongside the tool's result.
---

A tool's result is text and JSON, which is fine for a model but often poor
for the person reading along. Monthly sales read better as a chart, and a
list of flights reads better as a table you can sort. The MCP Apps
extension lets a tool name an HTML page, and a host that supports the
extension shows that page in a sandboxed frame next to the conversation,
with the tool's result as its data.

FastMCP for Go 0.1.0 supports apps at the protocol level: it links a tool to
a page and serves the page as a resource. You write the HTML and its
JavaScript yourself. Python FastMCP's app framework and UI components are
not part of this release.

## Linking a tool to a page

An app has two parts:

1. A resource that holds the page. Its URI uses the `ui://` scheme, and its
   MIME type is `fastmcp.MIMETypeApp`, which is
   `text/html;profile=mcp-app`. A resource or template at a `ui://` URI
   has that MIME type unless you set another with `fastmcp.MIMEType`, so
   the examples here can leave it out.
2. A tool registered with `fastmcp.UI`, which names that resource. `UI`
   sets `_meta.ui.resourceUri` on the tool, which is where a host looks for
   the page.

The tool itself is an ordinary tool. Its structured result is what the page
receives, so give it a struct result:

```go
type SalesQuery struct {
	Region string `json:"region" jsonschema:"Sales region, such as emea"`
}

type SalesFigures struct {
	Region string    `json:"region"`
	Months []float64 `json:"months"`
}

func salesByMonth(_ context.Context, in SalesQuery) (SalesFigures, error) {
	return SalesFigures{Region: in.Region, Months: []float64{12.5, 14, 13.25}}, nil
}
```

The page is a resource like any other; see [Resources](resources.md). This
one is a constant:

```go
const salesChartHTML = `<!doctype html>
<title>Sales</title>
<canvas id="chart"></canvas>`

func salesChart(context.Context) (string, error) {
	return salesChartHTML, nil
}
```

Register both, and a client sees the link in the tool's `_meta`:

```go
func ExampleUI() {
	s := fastmcp.New("sales")
	fastmcp.AddTool(s, "sales_by_month", salesByMonth,
		fastmcp.Description("Monthly sales for one region, shown as a chart."),
		fastmcp.UI("ui://sales/chart"))
	fastmcp.AddResource(s, "ui://sales/chart", salesChart, fastmcp.MIMEType(fastmcp.MIMETypeApp))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	tools, err := c.ListTools(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Println(tools[0].Meta["ui"])
	_ = c.Close()
	// Output: map[resourceUri:ui://sales/chart]
}
```

The page reads back with the app MIME type:

```go
func ExampleMIMETypeApp() {
	s := fastmcp.New("sales")
	fastmcp.AddResource(s, "ui://sales/chart", salesChart, fastmcp.MIMEType(fastmcp.MIMETypeApp))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	page, err := c.ReadResource(ctx, "ui://sales/chart")
	if err != nil {
		panic(err)
	}
	fmt.Println(page.Contents[0].MIMEType)
	fmt.Println(page.Contents[0].Text)
	_ = c.Close()
	// Output:
	// text/html;profile=mcp-app
	// <!doctype html>
	// <title>Sales</title>
	// <canvas id="chart"></canvas>
}
```

## Configuring the app

`fastmcp.UI` names the page and nothing else. `fastmcp.App` takes a typed
`fastmcp.AppConfig`, which sets everything the Apps extension puts in
`_meta.ui`. Only the fields you set are sent.

```go
func ExampleAppConfig() {
	s := fastmcp.New("sales")
	fastmcp.AddTool(s, "chart", noop, fastmcp.App(fastmcp.AppConfig{
		ResourceURI: "ui://sales/chart",
		Visibility:  []fastmcp.AppVisibility{fastmcp.VisibleToModel, fastmcp.VisibleToApp},
		Domain:      "sales.example.com",
	}))
	c := mustConnect(s)
	tools, _ := c.ListTools(context.Background())
	printJSON(tools[0].Meta["ui"])
	_ = c.Close()
	// Output: {"domain":"sales.example.com","resourceUri":"ui://sales/chart","visibility":["model","app"]}
}
```

The fields are:

| Field | Meaning |
| --- | --- |
| `ResourceURI` | The `ui://` page for a tool. Tools only. |
| `Visibility` | Who calls the tool: `VisibleToModel`, `VisibleToApp`, or both. It tells the host who the tool is for. It is not access control, because a direct `tools/call` still reaches the tool. Tools only. |
| `CSP` | The origins the page may contact or load from: `ConnectDomains`, `ResourceDomains`, `FrameDomains`, and `BaseURIDomains`. |
| `Permissions` | Browser features the page asks the host to grant: `Camera`, `Microphone`, `Geolocation`, and `ClipboardWrite`. A host may refuse. |
| `Domain` | The origin the host serves the page from. |
| `PrefersBorder` | Whether the page wants a visible border. Unset leaves it to the host. |
| `Extra` | Keys a newer version of the extension defines, which this type has no field for. `CSP` and `Permissions` have an `Extra` too. |

On a resource, which is the page itself, set the display fields. The
resource's `App` option sets the page's `CSP`, `Permissions`, `Domain`, and
`PrefersBorder`:

```go
func ExampleApp() {
	s := fastmcp.New("sales")
	border := true
	fastmcp.AddResource(s, "ui://sales/chart", func(context.Context) (string, error) { return "<canvas></canvas>", nil },
		fastmcp.App(fastmcp.AppConfig{
			CSP:           &fastmcp.AppCSP{ConnectDomains: []string{"https://api.example.com"}},
			Permissions:   &fastmcp.AppPermissions{Geolocation: true},
			PrefersBorder: &border,
		}))
	c := mustConnect(s)
	resources, _ := c.ListResources(context.Background())
	printJSON(resources[0].Meta["ui"])
	_ = c.Close()
	// Output: {"csp":{"connectDomains":["https://api.example.com"]},"permissions":{"geolocation":{}},"prefersBorder":true}
}
```

Registering panics when a tool's page is not a `ui://` URI, when a
visibility is neither `model` nor `app`, and when a resource sets
`ResourceURI` or `Visibility`. When a tool gets a page from both `App` and
`UI`, the page from `UI` wins.

`fastmcp.ModelVisible` reads a component's `_meta` and reports whether the
model should see it. Code that puts tools in front of the model without a
host in between, such as a search result, calls it to leave out the tools
whose visibility is only `app`. It reads the `_meta` of a tool this server
registered and of one decoded from JSON.

## Checking the links

A host fetches a tool's page when it first shows the tool, so a link to a
page that nobody serves fails late. `Server.CheckAppLinks` returns an error
that names each tool whose page no fixed resource of the server serves. It
does not look at templates or providers, so do not call it on a server that
serves its pages that way:

```go
func ExampleServer_CheckAppLinks() {
	s := fastmcp.New("sales")
	fastmcp.AddTool(s, "chart", noop, fastmcp.UI("ui://sales/chart"))
	fmt.Println(s.CheckAppLinks())
	// Output: fastmcp: tool "chart" links to "ui://sales/chart", which no resource serves
}
```

## Hosts without apps

A host that does not support MCP Apps ignores `_meta.ui` and uses the
tool's result as it would any other. Write the tool's description and
result so the tool is still useful without the page.
