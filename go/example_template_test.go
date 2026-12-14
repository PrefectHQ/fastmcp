package fastmcp_test

import (
	"context"
	"fmt"
	"log"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

type NoteRef struct {
	ID string `json:"id"`
}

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

type FilePath struct {
	Path string `json:"path"`
}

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

type HostPath struct {
	Path string `json:"path"`
}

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

type GitRef struct {
	Ref string `json:"git-ref"`
}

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
