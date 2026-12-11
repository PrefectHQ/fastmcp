package openapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/openapi"
)

func ExampleNew() {
	server, err := openapi.New("Pets", []byte(petsDoc), openapi.WithBaseURL("https://pets.example/api"))
	if err != nil {
		panic(err)
	}
	fmt.Println(server.Name())
	// Output: Pets
}

func ExampleNewProvider() {
	provider, err := openapi.NewProvider([]byte(petsDoc), openapi.WithBaseURL("https://pets.example/api"))
	if err != nil {
		panic(err)
	}
	server := fastmcp.New("Catalog")
	server.AddProvider(provider, fastmcp.WithNamespace("pets"))
	fmt.Println(server.ToolNameBeforeTransforms(context.Background(), "pets_get_pet"))
	// Output: pets_get_pet true
}

func exampleProvider(opts ...openapi.Option) fastmcp.Provider {
	provider, err := openapi.NewProvider([]byte(petsDoc), append([]openapi.Option{openapi.WithServerURL()}, opts...)...)
	if err != nil {
		panic(err)
	}
	return provider
}

func printToolNames(opts ...openapi.Option) {
	tools, err := exampleProvider(opts...).ListTools(context.Background())
	if err != nil {
		panic(err)
	}
	for _, tool := range tools {
		fmt.Println(tool.Name)
	}
}

func ExampleWithBaseURL() {
	printToolNames(openapi.WithBaseURL("https://pets.example/v1"))
	// Output: get_pet
}

func ExampleWithServerURL() {
	printToolNames(openapi.WithServerURL())
	// Output: get_pet
}

func ExampleOption() {
	opts := []openapi.Option{openapi.WithServerURL(), openapi.WithNames(map[string]string{"get_pet": "lookup"})}
	printToolNames(opts...)
	// Output: lookup
}

func ExampleWithRouteMaps() {
	provider := exampleProvider(openapi.WithRouteMaps(
		openapi.RouteMap{Methods: []string{"DELETE"}, Type: openapi.Exclude},
		openapi.RouteMap{Methods: []string{"GET"}, Pattern: regexp.MustCompile(`\{`), Type: openapi.ResourceTemplate},
	))
	templates, _ := provider.ListResourceTemplates(context.Background())
	fmt.Println(templates[0].URITemplate)
	// Output: resource://get_pet/{id}
}

func ExampleRouteMap() {
	printToolNames(openapi.WithRouteMaps(openapi.RouteMap{Tags: []string{"pets"}, Type: openapi.Tool}))
	// Output: get_pet
}

func ExampleTool() {
	printToolNames(openapi.WithRouteMaps(openapi.RouteMap{Type: openapi.Tool}))
	// Output: get_pet
}

func ExampleResource() {
	const spec = `{"openapi":"3.1.0","info":{"title":"Pets","version":"1"},"paths":{
		"/pets":{"get":{"operationId":"list_pets","responses":{"200":{"description":"OK"}}}}
	}}`
	provider, err := openapi.NewProvider([]byte(spec), openapi.WithBaseURL("https://pets.example"),
		openapi.WithRouteMaps(openapi.RouteMap{Methods: []string{"GET"}, Type: openapi.Resource}))
	if err != nil {
		panic(err)
	}
	resources, _ := provider.ListResources(context.Background())
	fmt.Println(resources[0].URI)
	// Output: resource://list_pets
}

func ExampleResourceTemplate() {
	provider := exampleProvider(openapi.WithRouteMaps(openapi.RouteMap{Type: openapi.ResourceTemplate}))
	templates, _ := provider.ListResourceTemplates(context.Background())
	fmt.Println(templates[0].URITemplate)
	// Output: resource://get_pet/{id}
}

func ExampleExclude() {
	provider := exampleProvider(openapi.WithRouteMaps(openapi.RouteMap{Methods: []string{"GET"}, Type: openapi.Exclude}))
	tools, _ := provider.ListTools(context.Background())
	fmt.Println(len(tools))
	// Output: 0
}

func ExampleWithNames() {
	printToolNames(openapi.WithNames(map[string]string{"get_pet": "find_pet"}))
	// Output: find_pet
}

func ExampleRoute() {
	exampleProvider(openapi.WithComponentFunc(func(route openapi.Route, _ *openapi.Component) {
		fmt.Println(route.Method, route.Path, route.OperationID)
	}))
	// Output: GET /pets/{id} get_pet
}

func ExampleComponentType() {
	printToolNames(openapi.WithRouteMapFunc(func(route openapi.Route, fallback openapi.ComponentType) openapi.ComponentType {
		if route.Method == http.MethodDelete {
			return openapi.Exclude
		}
		return fallback
	}))
	// Output: get_pet
}

func ExampleWithRouteMapFunc() {
	provider := exampleProvider(openapi.WithRouteMapFunc(func(route openapi.Route, fallback openapi.ComponentType) openapi.ComponentType {
		if route.OperationID == "get_pet" {
			return openapi.ResourceTemplate
		}
		return fallback
	}))
	templates, _ := provider.ListResourceTemplates(context.Background())
	fmt.Println(templates[0].Name)
	// Output: get_pet
}

func ExampleComponent() {
	printToolNames(openapi.WithComponentFunc(func(_ openapi.Route, c *openapi.Component) {
		c.Name = "pet_by_id"
	}))
	// Output: pet_by_id
}

func ExampleWithComponentFunc() {
	provider := exampleProvider(openapi.WithComponentFunc(func(route openapi.Route, c *openapi.Component) {
		c.Title = route.Summary
	}))
	tools, _ := provider.ListTools(context.Background())
	fmt.Println(tools[0].Title)
	// Output: Read a pet
}

func ExampleWithTags() {
	provider := exampleProvider(openapi.WithTags("catalog"))
	tools, _ := provider.ListTools(context.Background())
	fmt.Println(tools[0].Meta["fastmcp"])
	// Output: map[tags:[catalog pets]]
}

func ExampleDefaultTimeout() {
	fmt.Println(openapi.DefaultTimeout)
	// Output: 30s
}

func ExampleDefaultMaxResponseSize() {
	fmt.Println(openapi.DefaultMaxResponseSize)
	// Output: 1048576
}

func ExampleWithTimeout() {
	printToolNames(openapi.WithTimeout(5 * time.Second))
	// Output: get_pet
}

func ExampleWithMaxResponseSize() {
	printToolNames(openapi.WithMaxResponseSize(64 << 10))
	// Output: get_pet
}

func ExampleWithHTTPClient() {
	printToolNames(openapi.WithHTTPClient(&http.Client{Timeout: 5 * time.Second}))
	// Output: get_pet
}

func ExampleWithoutOutputValidation() {
	provider := exampleProvider(openapi.WithoutOutputValidation())
	tools, _ := provider.ListTools(context.Background())
	schema, _ := json.Marshal(tools[0].OutputSchema)
	fmt.Println(string(schema))
	// Output: {"type":"object","additionalProperties":true}
}

func ExampleWithForwardedHeaders() {
	printToolNames(openapi.WithForwardedHeaders("X-Request-ID"))
	// Output: get_pet
}

func ExampleWithoutForwardedHeaders() {
	printToolNames(openapi.WithoutForwardedHeaders())
	// Output: get_pet
}

func ExampleWithServerOptions() {
	server, err := openapi.New("Pets", []byte(petsDoc), openapi.WithServerURL(),
		openapi.WithServerOptions(fastmcp.WithMaskErrorDetails()))
	if err != nil {
		panic(err)
	}
	fmt.Println(server.Name())
	// Output: Pets
}
