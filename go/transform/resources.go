package transform

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// ResourcesAsTools returns a transform that adds two read-only tools, for
// clients that support only tools: list_resources, which lists the
// server's resources and templates, and read_resource, which reads one by
// URI. Python FastMCP's ResourcesAsTools. Both call the server the
// request reached, through its middleware, as a client's resources/list,
// resources/templates/list, and resources/read would, so its auth checks
// and middleware apply. The tools take the place of any tools of the
// same names below the transform.
func ResourcesAsTools() fastmcp.Transform {
	return &syntheticTools{tools: []fastmcp.Tool{
		fastmcp.NewTool("list_resources", listResources, fastmcp.Description(listResourcesDescription), fastmcp.ReadOnly()),
		fastmcp.NewTool("read_resource", readResource, fastmcp.Description(readResourceDescription), fastmcp.ReadOnly()),
	}}
}

const listResourcesDescription = "List all available resources and resource templates.\n\n" +
	"Returns JSON with resource metadata. Static resources have a\n" +
	"'uri' field, while templates have a 'uri_template' field with\nplaceholders like {name}."

const readResourceDescription = "Read a resource by its URI.\n\n" +
	"For static resources, provide the exact URI. For templated\n" +
	"resources, provide the URI with template parameters filled in.\n\n" +
	"Returns the resource content as a string. Binary content is\nbase64-encoded."

type resourceEntry struct {
	URI         string  `json:"uri"`
	Name        string  `json:"name"`
	Description *string `json:"description"`
	MIMEType    *string `json:"mime_type"`
}

type templateEntry struct {
	URITemplate string  `json:"uri_template"`
	Name        string  `json:"name"`
	Description *string `json:"description"`
}

func listResources(ctx context.Context, _ struct{}) (string, error) {
	resources, err := fastmcp.ListResources(ctx)
	if err != nil {
		return "", err
	}
	templates, err := fastmcp.ListResourceTemplates(ctx)
	if err != nil {
		return "", err
	}
	out := make([]any, 0, len(resources)+len(templates))
	for _, r := range resources {
		out = append(out, resourceEntry{URI: r.URI, Name: r.Name, Description: orNull(r.Description), MIMEType: orNull(r.MIMEType)})
	}
	for _, t := range templates {
		out = append(out, templateEntry{URITemplate: t.URITemplate, Name: t.Name, Description: orNull(t.Description)})
	}
	return indented(out), nil
}

type readResourceArgs struct {
	URI string `json:"uri" jsonschema:"The URI of the resource to read"`
}

type readContent struct {
	Content  string  `json:"content"`
	MIMEType *string `json:"mime_type"`
}

func readResource(ctx context.Context, args readResourceArgs) (string, error) {
	res, err := fastmcp.ReadResource(ctx, args.URI)
	if errors.Is(err, fastmcp.ErrNotFound) {
		return "", fastmcp.Errorf("unknown resource %q", args.URI)
	}
	if err != nil {
		return "", err
	}
	contents := make([]readContent, 0, len(res.Contents))
	for _, c := range res.Contents {
		text := c.Text
		if c.Blob != nil {
			text = base64.StdEncoding.EncodeToString(c.Blob)
		}
		contents = append(contents, readContent{Content: text, MIMEType: orNull(c.MIMEType)})
	}
	if len(contents) == 1 {
		return contents[0].Content, nil
	}
	raw, _ := json.Marshal(contents)
	return string(raw), nil
}
