package fastmcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func ExampleServer_Manifest() {
	s := fastmcp.New("orders", fastmcp.WithVersion("1.4.0"))
	fastmcp.AddTool(s, "ship", noop, fastmcp.Tags("fulfilment"))

	manifest, err := s.Manifest(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	var doc struct {
		Server struct{ Name, Version string }
		Tools  []struct {
			Key  string
			Tags []string
		}
	}
	if err := json.Unmarshal(manifest, &doc); err != nil {
		log.Fatal(err)
	}
	fmt.Println(doc.Server.Name, doc.Server.Version)
	fmt.Println(doc.Tools[0].Key, doc.Tools[0].Tags)
	// Output:
	// orders 1.4.0
	// tool:ship@ [fulfilment]
}

func ExampleName() {
	s := fastmcp.New("orders")
	fastmcp.AddResource(s, "data://config", returns("{}", nil), fastmcp.Name("config"))

	c := mustConnect(s)
	resources, err := c.ListResources(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(resources[0].Name)
	_ = c.Close()
	// Output: config
}

func ExampleReadOnlyHint() {
	s := fastmcp.New("orders")
	fastmcp.AddTool(s, "ship", noop, fastmcp.ReadOnlyHint(false))

	manifest, err := s.Manifest(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	var doc struct {
		Tools []struct{ Annotations map[string]any }
	}
	if err := json.Unmarshal(manifest, &doc); err != nil {
		log.Fatal(err)
	}
	fmt.Println(doc.Tools[0].Annotations["read_only_hint"])
	// Output: false
}

func ExampleIdempotentHint() {
	s := fastmcp.New("orders")
	fastmcp.AddTool(s, "ship", noop, fastmcp.IdempotentHint(true))

	manifest, err := s.Manifest(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	var doc struct {
		Tools []struct{ Annotations map[string]any }
	}
	if err := json.Unmarshal(manifest, &doc); err != nil {
		log.Fatal(err)
	}
	fmt.Println(doc.Tools[0].Annotations["idempotent_hint"])
	// Output: true
}
