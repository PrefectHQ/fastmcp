package fastmcp_test

import (
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func ptr[T any](v T) *T { return &v }

func TestAppConfigIsTheUIMeta(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		config fastmcp.AppConfig
		want   string
	}{
		{"empty", fastmcp.AppConfig{}, `{}`},
		{"tool fields", fastmcp.AppConfig{
			ResourceURI: "ui://a", Visibility: []fastmcp.AppVisibility{fastmcp.VisibleToApp},
			Domain: "a.example.com", PrefersBorder: ptr(false),
		}, `{"domain":"a.example.com","prefersBorder":false,"resourceUri":"ui://a","visibility":["app"]}`},
		{"csp and permissions", fastmcp.AppConfig{
			CSP: &fastmcp.AppCSP{
				ConnectDomains: []string{"https://api"}, ResourceDomains: []string{"https://cdn"},
				FrameDomains: []string{"https://f"}, BaseURIDomains: []string{"https://b"},
			},
			Permissions: &fastmcp.AppPermissions{Camera: true, ClipboardWrite: true},
		}, `{"csp":{"baseUriDomains":["https://b"],"connectDomains":["https://api"],"frameDomains":["https://f"],"resourceDomains":["https://cdn"]},` +
			`"permissions":{"camera":{},"clipboardWrite":{}}}`},
		{"extra keys", fastmcp.AppConfig{
			Domain: "d", Extra: map[string]any{"future": 1, "domain": "ignored"},
			CSP:         &fastmcp.AppCSP{Extra: map[string]any{"mediaDomains": []string{"m"}}},
			Permissions: &fastmcp.AppPermissions{Microphone: true, Geolocation: true, Extra: map[string]any{"usb": map[string]any{}}},
		}, `{"csp":{"mediaDomains":["m"]},"domain":"d","future":1,` +
			`"permissions":{"geolocation":{},"microphone":{},"usb":{}}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("apps")
			fastmcp.AddTool(s, "t", says[noParams]("x"), fastmcp.App(tt.config))

			got := wireJSON(t, listedTool(t, connect(t, s), "t").Meta["ui"])

			if got != tt.want {
				t.Fatalf("got  %s\nwant %s", got, tt.want)
			}
		})
	}
}

func TestAppOnAResourceSendsItsDisplayFields(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("apps")
	fastmcp.AddResource(s, "ui://page", says0("<p>"), fastmcp.App(fastmcp.AppConfig{PrefersBorder: ptr(true)}))
	fastmcp.AddResourceTemplate(s, "ui://pages/{name}", says[nameParams]("<p>"), fastmcp.App(fastmcp.AppConfig{Domain: "d"}))
	cs := connect(t, s)

	res, err := cs.ListResources(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	tmpl, err := cs.ListResourceTemplates(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	got := wireJSON(t, []any{res.Resources[0].Meta, tmpl.ResourceTemplates[0].Meta})
	if want := `[{"fastmcp":{"tags":[]},"ui":{"prefersBorder":true}},{"fastmcp":{"tags":[]},"ui":{"domain":"d"}}]`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestUIWinsOverTheAppPageAndKeepsMetaEntries(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("apps")
	fastmcp.AddTool(s, "t", says[noParams]("x"),
		fastmcp.Meta(map[string]any{"ui": map[string]any{"other": "kept"}}),
		fastmcp.App(fastmcp.AppConfig{ResourceURI: "ui://app", Domain: "d"}),
		fastmcp.UI("ui://ui"))

	got := wireJSON(t, listedTool(t, connect(t, s), "t").Meta["ui"])

	if want := `{"domain":"d","other":"kept","resourceUri":"ui://ui"}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestInvalidAppConfigPanicsAtRegistration(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		add  func(*fastmcp.Server)
		want string
	}{
		{"tool page scheme", func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "t", says[noParams]("x"), fastmcp.UI("https://example.com/page"))
		}, `fastmcp: tool "t": app page "https://example.com/page" must use the ui:// scheme`},
		{"app page scheme", func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "t", says[noParams]("x"), fastmcp.App(fastmcp.AppConfig{ResourceURI: "page"}))
		}, `fastmcp: tool "t": app page "page" must use the ui:// scheme`},
		{"visibility", func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "t", says[noParams]("x"), fastmcp.App(fastmcp.AppConfig{Visibility: []fastmcp.AppVisibility{"user"}}))
		}, `fastmcp: tool "t": app visibility "user" must be "model" or "app"`},
		{"resource page", func(s *fastmcp.Server) {
			fastmcp.AddResource(s, "ui://p", says0("x"), fastmcp.App(fastmcp.AppConfig{ResourceURI: "ui://q"}))
		}, `fastmcp: resource "ui://p": an app resource cannot set ResourceURI; the resource is the page, and a tool names it with UI`},
		{"resource visibility", func(s *fastmcp.Server) {
			fastmcp.AddResourceTemplate(s, "ui://p/{name}", says[nameParams]("x"),
				fastmcp.App(fastmcp.AppConfig{Visibility: []fastmcp.AppVisibility{fastmcp.VisibleToApp}}))
		}, `fastmcp: resource template "ui://p/{name}": an app resource cannot set Visibility; it applies to tools`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := panicMessage(func() { tt.add(fastmcp.New("apps")) }); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCheckAppLinks(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("apps")
	fastmcp.AddTool(s, "linked", says[noParams]("x"), fastmcp.UI("ui://linked"))
	fastmcp.AddTool(s, "dangling", says[noParams]("x"), fastmcp.UI("ui://missing"))
	fastmcp.AddTool(s, "later", says[noParams]("x"), fastmcp.App(fastmcp.AppConfig{ResourceURI: "ui://other"}))
	fastmcp.AddTool(s, "plain", says[noParams]("x"))
	fastmcp.AddTool(s, "later", says[noParams]("x"))
	fastmcp.AddResource(s, "ui://linked", says0("<p>"))

	err := s.CheckAppLinks()

	if want := `fastmcp: tool "dangling" links to "ui://missing", which no resource serves`; err == nil || err.Error() != want {
		t.Fatalf("got %v, want %s", err, want)
	}
}

func TestCheckAppLinksPassesWhenEveryPageIsServed(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("apps")
	fastmcp.AddTool(s, "t", says[noParams]("x"), fastmcp.UI("ui://page"))
	fastmcp.AddResource(s, "ui://page", says0("<p>"))

	if err := s.CheckAppLinks(); err != nil {
		t.Fatal(err)
	}
}

func TestModelVisible(t *testing.T) {
	t.Parallel()
	decoded := func(js string) mcp.Meta {
		var m mcp.Meta
		if err := json.Unmarshal([]byte(js), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	tests := []struct {
		name string
		meta mcp.Meta
		want bool
	}{
		{"no meta", nil, true},
		{"no ui", mcp.Meta{"a": 1}, true},
		{"ui is not a map", mcp.Meta{"ui": true}, true},
		{"no visibility", decoded(`{"ui":{}}`), true},
		{"visibility is not a list", decoded(`{"ui":{"visibility":"app"}}`), true},
		{"decoded with model", decoded(`{"ui":{"visibility":["app","model"]}}`), true},
		{"decoded app only", decoded(`{"ui":{"visibility":["app"]}}`), false},
		{"decoded empty", decoded(`{"ui":{"visibility":[]}}`), false},
		{"typed with model", mcp.Meta{"ui": map[string]any{"visibility": []fastmcp.AppVisibility{"model"}}}, true},
		{"typed app only", mcp.Meta{"ui": map[string]any{"visibility": []fastmcp.AppVisibility{"app"}}}, false},
		{"strings app only", mcp.Meta{"ui": map[string]any{"visibility": []string{"app"}}}, false},
		{"strings with model", mcp.Meta{"ui": map[string]any{"visibility": []string{"model"}}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := fastmcp.ModelVisible(tt.meta); got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestModelVisibleReadsAToolThatWasListed(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("apps")
	fastmcp.AddTool(s, "t", says[noParams]("x"), fastmcp.App(fastmcp.AppConfig{Visibility: []fastmcp.AppVisibility{fastmcp.VisibleToApp}}))

	if fastmcp.ModelVisible(listedTool(t, connect(t, s), "t").Meta) {
		t.Fatal("an app-only tool is visible to the model")
	}
}

func TestUnmarshalableExtraKeysAreMarshalErrors(t *testing.T) {
	t.Parallel()
	bad := map[string]any{"f": func() {}}
	tests := []struct {
		name  string
		value any
	}{
		{"config extra", fastmcp.AppConfig{Extra: bad}},
		{"csp extra", fastmcp.AppConfig{CSP: &fastmcp.AppCSP{Extra: bad}}},
		{"permissions extra", fastmcp.AppPermissions{Extra: bad}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := json.Marshal(tt.value); err == nil {
				t.Fatal("marshaling succeeded")
			}
		})
	}
}

func TestCheckAppLinksIgnoresARemovedTool(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("apps")
	fastmcp.AddTool(s, "show", says[noParams]("x"), fastmcp.UI("ui://missing"))
	s.RemoveTool("show")

	if err := s.CheckAppLinks(); err != nil {
		t.Fatal(err)
	}
}
