package fastmcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func ExampleWithServerCard() {
	s := fastmcp.New("weather", fastmcp.WithVersion("1.2.3"), fastmcp.WithServerCard(fastmcp.ServerCardConfig{
		Name:        "com.example/weather",
		Description: "Forecasts for any city.",
	}))

	routes, err := s.Routes()
	if err != nil {
		panic(err)
	}
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://localhost:8000/mcp/server-card", nil))
	fmt.Println(rec.Header().Get("Content-Type"))
	fmt.Println(rec.Body)
	// Output:
	// application/mcp-server-card+json
	// {"$schema":"https://static.modelcontextprotocol.io/schemas/v1/server-card.schema.json","name":"com.example/weather","version":"1.2.3","description":"Forecasts for any city.","remotes":[{"type":"streamable-http","url":"http://localhost:8000/mcp","supportedProtocolVersions":["2026-07-28"]}]}
}

func ExampleServerCardConfig() {
	card := fastmcp.ServerCardConfig{
		Name:        "com.example/weather",
		Description: "Forecasts for any city.",
		Title:       "Weather",
		// Set URL when a proxy fronts the server, so the card does not name
		// the address the server sees.
		URL: "https://weather.example.com/mcp",
		Headers: []fastmcp.ServerCardKeyValueInput{{
			Name:            "X-API-Key",
			ServerCardInput: fastmcp.ServerCardInput{Description: "Your API key.", IsRequired: true, IsSecret: true},
		}},
	}
	s := fastmcp.New("weather", fastmcp.WithVersion("1.2.3"), fastmcp.WithServerCard(card))

	routes, err := s.Routes()
	if err != nil {
		panic(err)
	}
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://localhost:8000/mcp/server-card", nil))
	var served fastmcp.ServerCard
	if err := json.Unmarshal(rec.Body.Bytes(), &served); err != nil {
		panic(err)
	}
	fmt.Println(served.Title, served.Remotes[0].URL, served.Remotes[0].Headers[0].Name)
	// Output: Weather https://weather.example.com/mcp X-API-Key
}

func ExampleServerCard() {
	card := fastmcp.ServerCard{
		Schema:      fastmcp.ServerCardSchemaURL,
		Name:        "com.example/weather",
		Version:     "1.2.3",
		Description: "Forecasts for any city.",
		Remotes:     []fastmcp.ServerCardRemote{{Type: "streamable-http", URL: "https://weather.example.com/mcp"}},
	}
	raw, err := json.Marshal(card)
	if err != nil {
		panic(err)
	}
	fmt.Println(string(raw))
	// Output: {"$schema":"https://static.modelcontextprotocol.io/schemas/v1/server-card.schema.json","name":"com.example/weather","version":"1.2.3","description":"Forecasts for any city.","remotes":[{"type":"streamable-http","url":"https://weather.example.com/mcp"}]}
}

func ExampleServerCard_Validate() {
	card := fastmcp.ServerCard{
		Schema:      fastmcp.ServerCardSchemaURL,
		Name:        "weather",
		Version:     "1.2.3",
		Description: "Forecasts for any city.",
	}
	fmt.Println(card.Validate())
	// Output: fastmcp: server card name: it must be a namespace, a slash, and a name, such as com.example/weather
}

func ExampleServerCardSchemaURL() {
	fmt.Println(fastmcp.ServerCardSchemaURL)
	// Output: https://static.modelcontextprotocol.io/schemas/v1/server-card.schema.json
}

func ExampleServerCardMediaType() {
	fmt.Println(fastmcp.ServerCardMediaType)
	// Output: application/mcp-server-card+json
}

func ExampleServerCardRepository() {
	repo := fastmcp.ServerCardRepository{URL: "https://github.com/example/weather", Source: "github", Subfolder: "server"}
	raw, _ := json.Marshal(repo)
	fmt.Println(string(raw))
	// Output: {"url":"https://github.com/example/weather","source":"github","subfolder":"server"}
}

func ExampleServerCardIcon() {
	icon := fastmcp.ServerCardIcon{Src: "https://example.com/icon.png", MIMEType: "image/png", Sizes: []string{"48x48"}, Theme: "dark"}
	raw, _ := json.Marshal(icon)
	fmt.Println(string(raw))
	// Output: {"src":"https://example.com/icon.png","mimeType":"image/png","sizes":["48x48"],"theme":"dark"}
}

func ExampleServerCardRemote() {
	remote := fastmcp.ServerCardRemote{
		Type:      "streamable-http",
		URL:       "https://{tenant}.example.com/mcp",
		Variables: map[string]fastmcp.ServerCardInput{"tenant": {Description: "Your tenant.", IsRequired: true}},
	}
	raw, _ := json.Marshal(remote)
	fmt.Println(string(raw))
	// Output: {"type":"streamable-http","url":"https://{tenant}.example.com/mcp","variables":{"tenant":{"description":"Your tenant.","isRequired":true}}}
}

func ExampleServerCardInput() {
	input := fastmcp.ServerCardInput{Description: "Region.", Format: "string", Default: "us", Choices: []string{"us", "eu"}}
	raw, _ := json.Marshal(input)
	fmt.Println(string(raw))
	// Output: {"description":"Region.","format":"string","default":"us","choices":["us","eu"]}
}

func ExampleServerCardKeyValueInput() {
	header := fastmcp.ServerCardKeyValueInput{
		Name:            "Authorization",
		ServerCardInput: fastmcp.ServerCardInput{Value: "Bearer {token}", IsSecret: true},
		Variables:       map[string]fastmcp.ServerCardInput{"token": {IsRequired: true}},
	}
	raw, _ := json.Marshal(header)
	fmt.Println(string(raw))
	// Output: {"name":"Authorization","isSecret":true,"value":"Bearer {token}","variables":{"token":{"isRequired":true}}}
}
