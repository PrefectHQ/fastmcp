package fastmcp_test

import (
	"context"
	"fmt"
	"log"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

type cityArg struct {
	City string `json:"city"`
}

// newWeather returns a server with one tool, forecast, and one resource,
// data://cities.
func newWeather() *fastmcp.Server {
	weather := fastmcp.New("weather")
	fastmcp.AddTool(weather, "forecast", func(_ context.Context, a cityArg) (string, error) {
		return "Sunny in " + a.City, nil
	})
	fastmcp.AddResource(weather, "data://cities", func(context.Context) (string, error) {
		return "London, Paris", nil
	})
	return weather
}

func ExampleServer_Mount() {
	gateway := fastmcp.New("gateway")
	gateway.Mount(newWeather(), fastmcp.WithNamespace("weather"))

	ctx := context.Background()
	c, err := client.Connect(ctx, gateway.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	forecast, err := client.CallToolAs[string](ctx, c, "weather_forecast", cityArg{City: "London"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(forecast)
	cities, err := c.ReadResource(ctx, "data://weather/cities")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(cities.Contents[0].Text)
	_ = c.Close()
	// Output:
	// Sunny in London
	// London, Paris
}

// printTools lists the tools of s through a client.
func printTools(s *fastmcp.Server) {
	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, tool := range tools {
		fmt.Println(tool.Name)
	}
	_ = c.Close()
}

func ExampleServer_Mount_live() {
	weather := newWeather()
	gateway := fastmcp.New("gateway")
	gateway.Mount(weather)

	// A tool added to the mounted server after mounting is served at once.
	fastmcp.AddTool(weather, "alerts", func(context.Context, cityArg) (string, error) {
		return "None", nil
	})

	printTools(gateway)
	// Output:
	// alerts
	// forecast
}

func ExampleWithNamespace() {
	gateway := fastmcp.New("gateway")
	gateway.Mount(newWeather(), fastmcp.WithNamespace("uk"))
	gateway.Mount(newWeather(), fastmcp.WithNamespace("fr"))

	printTools(gateway)
	// Output:
	// fr_forecast
	// uk_forecast
}

func ExampleWithToolNames() {
	gateway := fastmcp.New("gateway")
	gateway.Mount(newWeather(),
		fastmcp.WithToolNames(map[string]string{"forecast": "outlook"}),
		fastmcp.WithNamespace("weather"))

	printTools(gateway)
	// Output: weather_outlook
}

func ExampleProviderOption() {
	gateway := fastmcp.New("gateway")
	gateway.AddProvider(shoutProvider{}, fastmcp.WithNamespace("loud"))

	printTools(gateway)
	// Output: loud_shout
}

func ExampleNamespace() {
	ns := fastmcp.Namespace("weather")

	fmt.Println(ns.Name("forecast"))
	fmt.Println(ns.URI("data://cities"))
	// Output:
	// weather_forecast
	// data://weather/cities
}

func ExampleNamespace_Name() {
	fmt.Println(fastmcp.Namespace("math").Name("add"))
	// Output: math_add
}

func ExampleNamespace_URI() {
	ns := fastmcp.Namespace("math")

	fmt.Println(ns.URI("data://constants/{name}"))
	fmt.Println(ns.URI("urn:example:config"))
	// Output:
	// data://math/constants/{name}
	// urn:example:config
}

func ExampleNamespace_Provider() {
	gateway := fastmcp.New("gateway")
	gateway.AddProvider(fastmcp.Namespace("loud").Provider(shoutProvider{}))

	printTools(gateway)
	// Output: loud_shout
}
