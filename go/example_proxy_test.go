package fastmcp_test

import (
	"context"
	"fmt"
	"log"
	"net/http/httptest"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// forecastThrough calls the forecast tool of server for London and
// prints what it returns.
func forecastThrough(server *fastmcp.Server) {
	ctx := context.Background()
	c, err := client.Connect(ctx, server.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	forecast, err := client.CallToolAs[string](ctx, c, "forecast", cityArg{City: "London"})
	_ = c.Close()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(forecast)
}

func ExampleNewProxy() {
	weather := newWeather()
	proxy := fastmcp.NewProxy("weather-proxy", fastmcp.ProxyTransport(weather.InMemory()))
	forecastThrough(proxy)
	// Output: Sunny in London
}

func ExampleNewProxyProvider() {
	gateway := fastmcp.New("gateway")
	remote := fastmcp.NewProxyProvider(fastmcp.ProxyTransport(newWeather().InMemory()))
	gateway.AddProvider(remote, fastmcp.WithNamespace("weather"))

	ctx := context.Background()
	c, err := client.Connect(ctx, gateway.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	forecast, err := client.CallToolAs[string](ctx, c, "weather_forecast", cityArg{City: "Paris"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(forecast)
	_ = c.Close()
	// Output: Sunny in Paris
}

func ExampleProxyURL() {
	backend := httptest.NewServer(newWeather().Handler())
	defer backend.Close()

	proxy := fastmcp.NewProxy("weather-proxy", fastmcp.ProxyURL(backend.URL))
	forecastThrough(proxy)
	// Output: Sunny in London
}

// newTenantEcho returns a server whose tool, tenant, returns the X-Tenant
// header of its request.
func newTenantEcho() *fastmcp.Server {
	s := fastmcp.New("echo")
	fastmcp.AddTool(s, "tenant", func(ctx context.Context, _ struct{}) (string, error) {
		return fastmcp.AllHeaders(ctx).Get("X-Tenant"), nil
	})
	return s
}

// tenantThrough calls the tenant tool of server and prints what it
// returns.
func tenantThrough(server *fastmcp.Server) {
	ctx := context.Background()
	c, err := client.Connect(ctx, server.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tenant, err := client.CallToolAs[string](ctx, c, "tenant", struct{}{})
	_ = c.Close()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%q\n", tenant)
}

func ExampleWithBackendHeader() {
	backend := httptest.NewServer(newTenantEcho().Handler())
	defer backend.Close()

	target := fastmcp.ProxyURL(backend.URL, fastmcp.WithBackendHeader("X-Tenant", "acme"))
	tenantThrough(fastmcp.NewProxy("proxy", target))
	// Output: "acme"
}

func ExampleWithoutForwardedHeaders() {
	backend := httptest.NewServer(newTenantEcho().Handler())
	defer backend.Close()

	// The proxy's clients connect in memory, so they send no headers;
	// over HTTP, theirs would not reach the backend either.
	target := fastmcp.ProxyURL(backend.URL, fastmcp.WithoutForwardedHeaders())
	tenantThrough(fastmcp.NewProxy("proxy", target))
	// Output: ""
}

func ExampleWithBackendHTTPClient() {
	backend := httptest.NewTLSServer(newWeather().Handler())
	defer backend.Close()

	// The test server's client trusts its certificate.
	target := fastmcp.ProxyURL(backend.URL, fastmcp.WithBackendHTTPClient(backend.Client()))
	forecastThrough(fastmcp.NewProxy("weather-proxy", target))
	// Output: Sunny in London
}

func ExampleProxyCommand() {
	// This test binary serves a backend on stdio when it is given
	// serveBackendArg.
	program, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	args := []string{serveBackendArg}

	proxy := fastmcp.NewProxy("proxy", fastmcp.ProxyCommand(program, args))
	ctx := context.Background()
	if err = proxy.Start(ctx); err != nil {
		log.Fatal(err)
	}
	forecastThrough(proxy)
	// Shutdown stops the program.
	if err = proxy.Shutdown(ctx); err != nil {
		log.Fatal(err)
	}
	// Output: Sunny in London
}

// commandThrough starts a proxy to the test binary's backend, built with
// opts, prints what its tool named tool returns, and shuts it down.
func commandThrough(tool string, opts ...fastmcp.ProxyCommandOption) {
	program, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	proxy := fastmcp.NewProxy("proxy", fastmcp.ProxyCommand(program, []string{serveBackendArg}, opts...))
	ctx := context.Background()
	if err = proxy.Start(ctx); err != nil {
		log.Fatal(err)
	}
	c, err := client.Connect(ctx, proxy.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	out, err := client.CallToolAs[string](ctx, c, tool, struct{}{})
	_ = c.Close()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(out)
	if err = proxy.Shutdown(ctx); err != nil {
		log.Fatal(err)
	}
}

func ExampleWithCommandEnv() {
	// The program gets HOME, PATH, and the few others Python's MCP SDK
	// passes, and REGION.
	commandThrough("region", fastmcp.WithCommandEnv("REGION=eu-west-1"))
	// Output: eu-west-1
}

func ExampleWithCommandDir() {
	dir, err := os.MkdirTemp("", "backend")
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	// The tool returns the name of its working directory, without the
	// digits MkdirTemp adds.
	commandThrough("cwdName", fastmcp.WithCommandDir(dir))
	// Output: backend
}

func ExampleWithCommandStartTimeout() {
	// A launcher that downloads the program first may need longer than
	// the default minute.
	commandThrough("work", fastmcp.WithCommandStartTimeout(5*time.Minute))
	// Output: worked
}

func ExampleProxyCommandOption() {
	var opts []fastmcp.ProxyCommandOption
	opts = append(opts, fastmcp.WithCommandEnv("REGION=us-east-2"), fastmcp.WithCommandStartTimeout(time.Minute))
	commandThrough("region", opts...)
	// Output: us-east-2
}

func ExampleWithProxySkills() {
	backend := fastmcp.New("backend")
	backend.AddSkill(skills.Must(skills.New("deploy", "Deploy a service.", "Run the deploy tool.", nil)))

	gateway := fastmcp.New("gateway")
	target := fastmcp.ProxyTransport(backend.InMemory())
	// AddSkillsProvider puts the backend's skills in skills/list and
	// skills/get.
	gateway.AddSkillsProvider(fastmcp.NewProxyProvider(target, fastmcp.WithProxySkills()))

	ctx := context.Background()
	c, err := client.Connect(ctx, gateway.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	entries, err := c.ListSkills(ctx)
	_ = c.Close()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(entries[0].URI)
	// Output: skill://deploy/SKILL.md
}

func ExampleProxyProvider_Skills() {
	backend := fastmcp.New("backend")
	backend.AddSkill(skills.Must(skills.New("deploy", "Deploy a service.", "Run the deploy tool.", nil)))
	p := fastmcp.NewProxyProvider(fastmcp.ProxyTransport(backend.InMemory()), fastmcp.WithProxySkills())

	catalog, err := p.Skills(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(catalog["deploy"].Name())
	// Output: deploy
}

func ExampleProxyProvider_Start() {
	p := weatherProvider()
	ctx := context.Background()
	// A server calls Start and Stop around serving; a stopped provider
	// starts no program until it is started again.
	fmt.Println(p.Stop(ctx), p.Start(ctx))
	// Output: <nil> <nil>
}

func ExampleProxyTransport() {
	// Each request connects to the backend again, which an in-memory
	// transport allows.
	target := fastmcp.ProxyTransport(newWeather().InMemory())
	forecastThrough(fastmcp.NewProxy("weather-proxy", target))
	// Output: Sunny in London
}

// weatherTarget returns a target that reaches a newWeather server.
func weatherTarget() fastmcp.ProxyTarget {
	return fastmcp.ProxyTransport(newWeather().InMemory())
}

func ExampleProxyTarget() {
	forecastThrough(fastmcp.NewProxy("weather-proxy", weatherTarget()))
	// Output: Sunny in London
}

func ExampleProxyURLOption() {
	backend := httptest.NewServer(newTenantEcho().Handler())
	defer backend.Close()

	opts := []fastmcp.ProxyURLOption{fastmcp.WithBackendHeader("X-Tenant", "globex")}
	tenantThrough(fastmcp.NewProxy("proxy", fastmcp.ProxyURL(backend.URL, opts...)))
	// Output: "globex"
}

func ExampleWithProxyCacheTTL() {
	gateway := fastmcp.New("gateway")
	target := fastmcp.ProxyTransport(newWeather().InMemory())
	// The backend adds and removes tools often, so every call looks its
	// tool up again.
	gateway.AddProvider(fastmcp.NewProxyProvider(target, fastmcp.WithProxyCacheTTL(0)))
	forecastThrough(gateway)
	// Output: Sunny in London
}

func ExampleProxyOption() {
	opts := []fastmcp.ProxyOption{fastmcp.WithProxyCacheTTL(time.Minute)}
	gateway := fastmcp.New("gateway")
	gateway.AddProvider(fastmcp.NewProxyProvider(fastmcp.ProxyTransport(newWeather().InMemory()), opts...))
	forecastThrough(gateway)
	// Output: Sunny in London
}

// weatherProvider returns a provider of newWeather's components.
func weatherProvider() *fastmcp.ProxyProvider {
	return fastmcp.NewProxyProvider(fastmcp.ProxyTransport(newWeather().InMemory()))
}

func ExampleProxyProvider() {
	var p fastmcp.Provider = weatherProvider()
	tools, err := p.ListTools(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(tools[0].Name)
	// Output: forecast
}

func ExampleProxyProvider_ListTools() {
	tools, err := weatherProvider().ListTools(context.Background())
	fmt.Println(len(tools), err)
	// Output: 1 <nil>
}

func ExampleProxyProvider_CallTool() {
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "forecast", Arguments: []byte(`{"city":"Rome"}`)}}
	res, served, err := weatherProvider().CallTool(context.Background(), req)
	if result, ok := res.(*mcp.CallToolResult); ok {
		text, _ := result.Content[0].(*mcp.TextContent)
		fmt.Println(text.Text, served, err)
	}
	// Output: Sunny in Rome true <nil>
}

func ExampleProxyProvider_ListResources() {
	resources, err := weatherProvider().ListResources(context.Background())
	fmt.Println(resources[0].URI, err)
	// Output: data://cities <nil>
}

func ExampleProxyProvider_ListResourceTemplates() {
	templates, err := weatherProvider().ListResourceTemplates(context.Background())
	fmt.Println(len(templates), err)
	// Output: 0 <nil>
}

func ExampleProxyProvider_ReadResource() {
	req := &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: "data://cities"}}
	res, served, err := weatherProvider().ReadResource(context.Background(), req)
	fmt.Println(res.Contents[0].Text, served, err)
	// Output: London, Paris true <nil>
}

func ExampleProxyProvider_ListPrompts() {
	prompts, err := weatherProvider().ListPrompts(context.Background())
	fmt.Println(len(prompts), err)
	// Output: 0 <nil>
}

func ExampleProxyProvider_GetPrompt() {
	req := &mcp.GetPromptRequest{Params: &mcp.GetPromptParams{Name: "brief"}}
	_, served, err := weatherProvider().GetPrompt(context.Background(), req)
	// The backend has no prompt by that name, so another provider may
	// serve it.
	fmt.Println(served, err)
	// Output: false <nil>
}

func ExampleProxyProvider_Stop() {
	// Only a command target holds a connection between requests, so
	// stopping any other provider closes nothing.
	fmt.Println(weatherProvider().Stop(context.Background()))
	// Output: <nil>
}

func ExampleProxyProvider_ForbidsTasks() {
	backend := fastmcp.New("weather")
	p := fastmcp.NewProxyProvider(fastmcp.ProxyTransport(backend.InMemory()))

	// The tasks extension asks a provider whether it forbids tasks for a
	// tool; a proxy forbids them for every tool.
	fmt.Println(p.ForbidsTasks(context.Background(), "forecast"))
	// Output: true
}
