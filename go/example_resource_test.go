package fastmcp_test

import (
	"context"
	"fmt"
	"log"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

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

type ConfigSettings struct {
	Theme    string `json:"theme"`
	PageSize int    `json:"page_size"`
}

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

func ExampleMIMEType() {
	s := fastmcp.New("notes")
	fastmcp.AddResource(s, "docs://changelog", func(context.Context) (string, error) {
		return "## 0.1.0\n\n- First release.\n", nil
	}, fastmcp.MIMEType("text/markdown"))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.ReadResource(ctx, "docs://changelog")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Contents[0].MIMEType)
	_ = c.Close()
	// Output: text/markdown
}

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

type ConfigKey struct {
	Key string `json:"key"`
}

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
