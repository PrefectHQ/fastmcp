package fastmcp_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"strings"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// examples holds the Server Card extension's example cards.
var examples = os.DirFS("testdata/servercard")

// readCard decodes the extension's example card at path in examples.
func readCard(t *testing.T, path string) (fastmcp.ServerCard, error) {
	t.Helper()
	raw, err := fs.ReadFile(examples, path)
	if err != nil {
		t.Fatal(err)
	}
	var card fastmcp.ServerCard
	return card, json.Unmarshal(raw, &card)
}

func TestTheExtensionsValidExamplesValidate(t *testing.T) {
	t.Parallel()
	paths, _ := fs.Glob(examples, "valid/*.json")
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			card, err := readCard(t, path)

			if err != nil || card.Validate() != nil {
				t.Fatalf("got %v and %v", err, card.Validate())
			}
		})
	}
	if len(paths) != 3 {
		t.Fatalf("found %d examples", len(paths))
	}
}

func TestTheExtensionsInvalidExamplesDoNotValidate(t *testing.T) {
	t.Parallel()
	paths, _ := fs.Glob(examples, "invalid/*.json")
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			card, err := readCard(t, path)

			if err == nil && card.Validate() == nil {
				t.Fatal("the card decoded and validated")
			}
		})
	}
	if len(paths) != 6 {
		t.Fatalf("found %d examples", len(paths))
	}
}

// validCard returns a card that validates, with change applied.
func validCard(change func(*fastmcp.ServerCard)) fastmcp.ServerCard {
	card := fastmcp.ServerCard{
		Schema: fastmcp.ServerCardSchemaURL, Name: "com.example/weather", Version: "1.2.3", Description: "Forecasts.",
		Remotes: []fastmcp.ServerCardRemote{{Type: "streamable-http", URL: "https://example.com/mcp"}},
	}
	change(&card)
	return card
}

func TestACardThatBreaksAConstraintFailsValidation(t *testing.T) {
	t.Parallel()
	remote := func(change func(*fastmcp.ServerCardRemote)) func(*fastmcp.ServerCard) {
		return func(c *fastmcp.ServerCard) { change(&c.Remotes[0]) }
	}
	cases := map[string]struct {
		change func(*fastmcp.ServerCard)
		field  string
	}{
		"schema":             {func(c *fastmcp.ServerCard) { c.Schema = "https://example.com/schema.json" }, "$schema"},
		"short name":         {func(c *fastmcp.ServerCard) { c.Name = "a/" }, "name"},
		"long name":          {func(c *fastmcp.ServerCard) { c.Name = "a/" + strings.Repeat("b", 199) }, "name"},
		"namespace":          {func(c *fastmcp.ServerCard) { c.Name = "com_example/weather" }, "name"},
		"local name":         {func(c *fastmcp.ServerCard) { c.Name = "com.example/a/b" }, "name"},
		"no namespace":       {func(c *fastmcp.ServerCard) { c.Name = "/weather" }, "name"},
		"empty version":      {func(c *fastmcp.ServerCard) { c.Version = "" }, "version"},
		"long version":       {func(c *fastmcp.ServerCard) { c.Version = strings.Repeat("1", 256) }, "version"},
		"caret range":        {func(c *fastmcp.ServerCard) { c.Version = "^1.2.3" }, "version"},
		"comparison range":   {func(c *fastmcp.ServerCard) { c.Version = ">=1.0" }, "version"},
		"x range":            {func(c *fastmcp.ServerCard) { c.Version = "1.X" }, "version"},
		"star range":         {func(c *fastmcp.ServerCard) { c.Version = "1.*" }, "version"},
		"spaced range":       {func(c *fastmcp.ServerCard) { c.Version = "1.0 - 2.0" }, "version"},
		"long description":   {func(c *fastmcp.ServerCard) { c.Description = strings.Repeat("d", 101) }, "description"},
		"long title":         {func(c *fastmcp.ServerCard) { c.Title = strings.Repeat("t", 101) }, "title"},
		"website":            {func(c *fastmcp.ServerCard) { c.WebsiteURL = "example.com" }, "websiteUrl"},
		"repository url":     {func(c *fastmcp.ServerCard) { c.Repository = &fastmcp.ServerCardRepository{URL: "x", Source: "github"} }, "repository.url"},
		"repository source":  {func(c *fastmcp.ServerCard) { c.Repository = &fastmcp.ServerCardRepository{URL: "https://x"} }, "repository.source"},
		"icon src":           {func(c *fastmcp.ServerCard) { c.Icons = []fastmcp.ServerCardIcon{{Src: "icon.png"}} }, "icons.src"},
		"icon theme":         {func(c *fastmcp.ServerCard) { c.Icons = []fastmcp.ServerCardIcon{{Src: "data:x", Theme: "blue"}} }, "icons.theme"},
		"remote type":        {remote(func(r *fastmcp.ServerCardRemote) { r.Type = "stdio" }), "remotes.type"},
		"relative url":       {remote(func(r *fastmcp.ServerCardRemote) { r.URL = "/mcp" }), "remotes.url"},
		"bare scheme":        {remote(func(r *fastmcp.ServerCardRemote) { r.URL = "https://" }), "remotes.url"},
		"spaced url":         {remote(func(r *fastmcp.ServerCardRemote) { r.URL = "https://a b" }), "remotes.url"},
		"digit placeholder":  {remote(func(r *fastmcp.ServerCardRemote) { r.URL = "{1host}/mcp" }), "remotes.url"},
		"empty placeholder":  {remote(func(r *fastmcp.ServerCardRemote) { r.URL = "{}/mcp" }), "remotes.url"},
		"open placeholder":   {remote(func(r *fastmcp.ServerCardRemote) { r.URL = "{host/mcp" }), "remotes.url"},
		"dashed placeholder": {remote(func(r *fastmcp.ServerCardRemote) { r.URL = "{the-host}/mcp" }), "remotes.url"},
		"header name": {remote(func(r *fastmcp.ServerCardRemote) {
			r.Headers = []fastmcp.ServerCardKeyValueInput{{}}
		}), "remotes.headers.name"},
		"variable format": {remote(func(r *fastmcp.ServerCardRemote) {
			r.Variables = map[string]fastmcp.ServerCardInput{"v": {Format: "date"}}
		}), "format"},
		"header format": {remote(func(r *fastmcp.ServerCardRemote) {
			r.Headers = []fastmcp.ServerCardKeyValueInput{{Name: "X", ServerCardInput: fastmcp.ServerCardInput{Format: "date"}}}
		}), "format"},
		"header variable format": {remote(func(r *fastmcp.ServerCardRemote) {
			r.Headers = []fastmcp.ServerCardKeyValueInput{{Name: "X", Variables: map[string]fastmcp.ServerCardInput{"v": {Format: "date"}}}}
		}), "format"},
		"extension key": {remote(func(r *fastmcp.ServerCardRemote) {
			r.ExtensionsInfo = map[string]map[string]any{"events": {}}
		}), "remotes.extensionsInfo"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := validCard(c.change).Validate()

			if err == nil || !strings.HasPrefix(err.Error(), "fastmcp: server card "+c.field+": ") {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestACardWithinTheConstraintsValidates(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*fastmcp.ServerCard){
		"placeholder url": func(c *fastmcp.ServerCard) { c.Remotes[0].URL = "{base_url}/mcp" },
		"http url":        func(c *fastmcp.ServerCard) { c.Remotes[0].URL = "http://localhost:8000/mcp" },
		"sse remote":      func(c *fastmcp.ServerCard) { c.Remotes[0].Type = "sse" },
		"no remotes":      func(c *fastmcp.ServerCard) { c.Remotes = nil },
		"200 characters":  func(c *fastmcp.ServerCard) { c.Name = "a/" + strings.Repeat("b", 198) },
		"date version":    func(c *fastmcp.ServerCard) { c.Version = "2026.07.28" },
		"prerelease":      func(c *fastmcp.ServerCard) { c.Version = "1.0.0-beta.1+x" },
		"themed icon": func(c *fastmcp.ServerCard) {
			c.Icons = []fastmcp.ServerCardIcon{{Src: "data:image/png;base64,AA", Theme: "light"}}
		},
		"100-rune title": func(c *fastmcp.ServerCard) { c.Title = strings.Repeat("é", 100) },
		"formatted inputs": func(c *fastmcp.ServerCard) {
			c.Remotes[0].Variables = map[string]fastmcp.ServerCardInput{"v": {Format: "filepath"}}
		},
		"prefixed ext info": func(c *fastmcp.ServerCard) { c.Remotes[0].ExtensionsInfo = map[string]map[string]any{"a/b": {}} },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if err := validCard(change).Validate(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
