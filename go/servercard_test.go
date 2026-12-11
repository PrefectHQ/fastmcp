package fastmcp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// weatherCard is the card configuration of the docs' example.
var weatherCard = fastmcp.ServerCardConfig{Name: "com.example/weather", Description: "Forecasts for any city."}

// carded returns a server at version 1.2.3 with cfg's card.
func carded(cfg fastmcp.ServerCardConfig, opts ...fastmcp.ServerOption) *fastmcp.Server {
	return fastmcp.New("weather", append([]fastmcp.ServerOption{
		withTestStateKey(), quiet(), fastmcp.WithVersion("1.2.3"), fastmcp.WithServerCard(cfg),
	}, opts...)...)
}

// getCard sends a GET for the card at url with header added.
func getCard(t *testing.T, url string, header http.Header) reply {
	t.Helper()
	return request(t, http.MethodGet, url+"/mcp/server-card", "", header)
}

func TestTheCardDescribesTheServerAndItsEndpoint(t *testing.T) {
	t.Parallel()
	url := served(t, carded(weatherCard))

	got := request(t, http.MethodGet, url+"/mcp/server-card", "localhost:8000", nil)

	want := `{"$schema":"https://static.modelcontextprotocol.io/schemas/v1/server-card.schema.json","name":"com.example/weather","version":"1.2.3","description":"Forecasts for any city.","remotes":[{"type":"streamable-http","url":"http://localhost:8000/mcp","supportedProtocolVersions":["2026-07-28"]}]}`
	if got.StatusCode != http.StatusOK || got.body != want {
		t.Fatalf("got %d %s", got.StatusCode, got.body)
	}
}

func TestTheCardHasTheHeadersABrowserAndACacheNeed(t *testing.T) {
	t.Parallel()
	url := served(t, carded(weatherCard))

	got := getCard(t, url, nil)

	want := map[string]string{
		"Content-Type":                  "application/mcp-server-card+json",
		"Cache-Control":                 "public, max-age=3600",
		"Vary":                          "Host",
		"Access-Control-Allow-Origin":   "*",
		"Access-Control-Allow-Methods":  "GET",
		"Access-Control-Allow-Headers":  "Content-Type, If-None-Match",
		"Access-Control-Expose-Headers": "ETag",
	}
	for name, value := range want {
		if got.Header.Get(name) != value {
			t.Errorf("%s is %q, want %q", name, got.Header.Get(name), value)
		}
	}
	if etag := got.Header.Get("ETag"); len(etag) != 34 || !strings.HasPrefix(etag, `"`) {
		t.Errorf("ETag is %q", etag)
	}
}

func TestEveryCardFieldIsInTheJSONShapeOfTheOtherPorts(t *testing.T) {
	t.Parallel()
	cfg := fastmcp.ServerCardConfig{
		Name: "com.example/weather", Description: "Forecasts.", Title: "Weather <beta>",
		WebsiteURL: "https://example.com", URL: "https://{tenant}.example.com/mcp",
		Repository: &fastmcp.ServerCardRepository{URL: "https://github.com/example/weather", Source: "github", Subfolder: "srv", ID: "42"},
		Icons:      []fastmcp.ServerCardIcon{{Src: "https://example.com/i.png", MIMEType: "image/png", Sizes: []string{"48x48"}, Theme: "dark"}},
		Headers: []fastmcp.ServerCardKeyValueInput{{
			Name:            "X-Key",
			ServerCardInput: fastmcp.ServerCardInput{Description: "Key", IsRequired: true, IsSecret: true, Format: "string", Placeholder: "{key}"},
			Variables:       map[string]fastmcp.ServerCardInput{"key": {Default: "k", Choices: []string{"k"}}},
		}},
		Variables:      map[string]fastmcp.ServerCardInput{"tenant": {Value: "acme"}},
		ExtensionsInfo: map[string]map[string]any{"io.modelcontextprotocol/events": {"keys": []any{}}},
		Meta:           map[string]any{"com.example/tier": "free"},
	}
	url := served(t, carded(cfg))

	got := getCard(t, url, nil)

	want := `{"$schema":"https://static.modelcontextprotocol.io/schemas/v1/server-card.schema.json","name":"com.example/weather","version":"1.2.3","description":"Forecasts.","title":"Weather <beta>","websiteUrl":"https://example.com","repository":{"url":"https://github.com/example/weather","source":"github","subfolder":"srv","id":"42"},"icons":[{"src":"https://example.com/i.png","mimeType":"image/png","sizes":["48x48"],"theme":"dark"}],"remotes":[{"type":"streamable-http","url":"https://{tenant}.example.com/mcp","headers":[{"name":"X-Key","description":"Key","isRequired":true,"isSecret":true,"format":"string","placeholder":"{key}","variables":{"key":{"default":"k","choices":["k"]}}}],"variables":{"tenant":{"value":"acme"}},"supportedProtocolVersions":["2026-07-28"],"extensionsInfo":{"io.modelcontextprotocol/events":{"keys":[]}}}],"_meta":{"com.example/tier":"free"}}`
	if got.body != want || got.Header.Get("Vary") != "" {
		t.Fatalf("got %s, Vary %q", got.body, got.Header.Get("Vary"))
	}
}

func TestTheCardMatchesWhatServerDiscoverReports(t *testing.T) {
	t.Parallel()
	s := carded(weatherCard)
	url := served(t, s)
	endpoint := httptest.NewServer(s.Handler())
	t.Cleanup(endpoint.Close)
	cs := connectHTTP(t, endpoint.URL)
	var card fastmcp.ServerCard

	discovered := cs.InitializeResult()
	err := json.Unmarshal([]byte(getCard(t, url, nil).body), &card)

	if err != nil || card.Version != discovered.ServerInfo.Version || len(card.Remotes) != 1 ||
		strings.Join(card.Remotes[0].SupportedProtocolVersions, ",") != discovered.ProtocolVersion {
		t.Fatalf("card %+v, discover %+v, %v", card, discovered, err)
	}
}

func TestTheETagIsTheSameForTheSameCard(t *testing.T) {
	t.Parallel()
	url := served(t, carded(weatherCard))

	first, second := getCard(t, url, nil), getCard(t, url, nil)

	if first.Header.Get("ETag") != second.Header.Get("ETag") {
		t.Fatalf("got %q and %q", first.Header.Get("ETag"), second.Header.Get("ETag"))
	}
}

func TestIfNoneMatchIsComparedWithTheETag(t *testing.T) {
	t.Parallel()
	url := served(t, carded(weatherCard))
	etag := getCard(t, url, nil).Header.Get("ETag")
	cases := map[string]struct {
		value string
		want  int
	}{
		"strong":       {etag, http.StatusNotModified},
		"weak":         {"W/" + etag, http.StatusNotModified},
		"wildcard":     {"*", http.StatusNotModified},
		"other tag":    {`"nope"`, http.StatusOK},
		"among others": {`"nope", ` + etag, http.StatusNotModified},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := getCard(t, url, http.Header{"If-None-Match": {c.value}})

			if got.StatusCode != c.want || c.want == http.StatusNotModified && (got.body != "" || got.Header.Get("ETag") != etag) {
				t.Fatalf("got %d %q", got.StatusCode, got.body)
			}
		})
	}
}

func TestAcceptIsReadByMediaTypeAndQuality(t *testing.T) {
	t.Parallel()
	url := served(t, carded(weatherCard))
	cases := map[string]struct {
		accept []string
		want   int
	}{
		"no header":              {nil, http.StatusOK},
		"any":                    {[]string{"*/*"}, http.StatusOK},
		"the card type":          {[]string{"application/mcp-server-card+json"}, http.StatusOK},
		"json":                   {[]string{"application/json"}, http.StatusOK},
		"a list with parameters": {[]string{"text/html, application/json;q=0.9"}, http.StatusOK},
		"html only":              {[]string{"text/html"}, http.StatusNotAcceptable},
		"refused by q=0":         {[]string{"application/json;q=0"}, http.StatusNotAcceptable},
		"card type refused":      {[]string{"application/mcp-server-card+json; q=0"}, http.StatusNotAcceptable},
		"upper case":             {[]string{"Application/JSON"}, http.StatusOK},
		"wildcard with q":        {[]string{"text/html, application/*;q=0.1"}, http.StatusOK},
		"q=0 then wildcard":      {[]string{"application/json;q=0, */*"}, http.StatusOK},
		"two headers":            {[]string{"text/html", "application/json"}, http.StatusOK},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := getCard(t, url, http.Header{"Accept": c.accept})

			if got.StatusCode != c.want {
				t.Fatalf("got %d", got.StatusCode)
			}
		})
	}
}

func TestEachMethodGetsTheCardsAnswer(t *testing.T) {
	t.Parallel()
	url := served(t, carded(weatherCard))
	cases := map[string]struct {
		status int
		allow  string
	}{
		http.MethodOptions: {http.StatusNoContent, ""},
		http.MethodPost:    {http.StatusMethodNotAllowed, "GET, HEAD, OPTIONS"},
		http.MethodDelete:  {http.StatusMethodNotAllowed, "GET, HEAD, OPTIONS"},
	}
	for method, c := range cases {
		t.Run(method, func(t *testing.T) {
			t.Parallel()

			got := request(t, method, url+"/mcp/server-card", "", nil)

			if got.StatusCode != c.status || got.Header.Get("Allow") != c.allow || got.body != "" ||
				got.Header.Get("Access-Control-Allow-Origin") != "*" {
				t.Fatalf("got %d %q %v", got.StatusCode, got.body, got.Header)
			}
		})
	}
}

func TestHeadGetsTheHeadersOfTheCardWithoutItsBody(t *testing.T) {
	t.Parallel()
	url := served(t, carded(weatherCard))

	head, get := request(t, http.MethodHead, url+"/mcp/server-card", "", nil), getCard(t, url, nil)

	if head.StatusCode != http.StatusOK || head.body != "" || head.Header.Get("ETag") != get.Header.Get("ETag") ||
		head.Header.Get("Content-Length") != strconv.Itoa(len(get.body)) {
		t.Fatalf("got %d %q %v", head.StatusCode, head.body, head.Header)
	}
}

func TestTheCardIsAtTheEndpointPathPlusServerCard(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ card, named string }{
		"/mcp":     {"/mcp/server-card", "/mcp"},
		"/api/mcp": {"/api/mcp/server-card", "/api/mcp"},
		"/api/":    {"/api/server-card", "/api/"},
		"/":        {"/server-card", "/"},
		"/my mcp":  {"/my%20mcp/server-card", "/my%20mcp"},
	}
	for path, c := range cases {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			url := served(t, carded(weatherCard), fastmcp.MCPPath(path))

			got := request(t, http.MethodGet, url+c.card, "", nil)

			if got.StatusCode != http.StatusOK || !strings.Contains(got.body, `"url":"`+url+c.named+`"`) {
				t.Fatalf("got %d %s", got.StatusCode, got.body)
			}
		})
	}
}

func TestNoCardIsServedUnlessTheServerHasOne(t *testing.T) {
	t.Parallel()
	url := served(t, fastmcp.New("web", withTestStateKey()))

	if got := getCard(t, url, nil); got.StatusCode != http.StatusNotFound {
		t.Fatalf("got %d", got.StatusCode)
	}
}

func TestRunServesTheCardWithoutABearerToken(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s := carded(weatherCard, logs.logger(), fastmcp.WithAuth(notesTokens()))
	done := runInBackground(t.Context(), s, fastmcp.WithListener(listen(t)))
	endpoint := logs.servingURL(t, done)

	card := request(t, http.MethodGet, endpoint+"/server-card", "", nil)
	metadata := request(t, http.MethodGet, strings.TrimSuffix(endpoint, "/mcp")+"/.well-known/oauth-protected-resource/mcp", "", nil)
	mcp := request(t, http.MethodPost, endpoint, "", nil)

	if card.StatusCode != http.StatusOK || metadata.StatusCode != http.StatusOK || mcp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("card %d, metadata %d, endpoint %d", card.StatusCode, metadata.StatusCode, mcp.StatusCode)
	}
}

func TestOnALoopbackBindTheCardGetsPythonsHostAndOriginChecks(t *testing.T) {
	t.Parallel()
	url := served(t, carded(weatherCard))
	cases := map[string]struct {
		host, origin string
		want         int
	}{
		"loopback host":   {"localhost", "", http.StatusOK},
		"other host":      {"evil.example", "", http.StatusMisdirectedRequest},
		"loopback origin": {"localhost", "http://localhost:3000", http.StatusOK},
		"other origin":    {"localhost", "https://app.example.com", http.StatusForbidden},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			header := http.Header{}
			if c.origin != "" {
				header.Set("Origin", c.origin)
			}

			got := request(t, http.MethodGet, url+"/mcp/server-card", c.host, header)

			if got.StatusCode != c.want {
				t.Fatalf("got %d", got.StatusCode)
			}
		})
	}
}

func TestOnAPublicBindAPageOnAnotherOriginMayReadTheCard(t *testing.T) {
	t.Parallel()
	ln, port := wildcardListener(t)
	logs := newLogRecorder()
	done := runInBackground(t.Context(), carded(weatherCard, logs.logger()), fastmcp.WithListener(ln))
	logs.servingURL(t, done)

	got := request(t, http.MethodGet, "http://127.0.0.1:"+port+"/mcp/server-card", "api.example.com", http.Header{"Origin": {"https://app.example.com"}})

	if got.StatusCode != http.StatusOK || !strings.Contains(got.body, `"url":"http://api.example.com/mcp"`) {
		t.Fatalf("got %d %s", got.StatusCode, got.body)
	}
}

func TestAHostThatIsNotAnAuthorityGets400InsteadOfACard(t *testing.T) {
	t.Parallel()
	routes, err := carded(weatherCard).Routes(fastmcp.HostOriginProtection(false))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"space":          "a b",
		"path":           "evil.example/a",
		"query":          "evil.example?x=1",
		"user info":      "user@evil.example",
		"empty":          "",
		"bad port":       "evil.example:http",
		"port alone":     ":80",
		"empty port":     "evil.example:",
		"signed port":    "evil.example:+80",
		"port 0":         "evil.example:0",
		"port too large": "1.2.3.4:99999",
		"bare IPv6":      "::1",
		"bracketed name": "[evil.example]:80",
	}
	for name, host := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/mcp/server-card", nil)
			req.Host = host
			rec := httptest.NewRecorder()

			routes.ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest || rec.Body.Len() != 0 {
				t.Fatalf("got %d %q", rec.Code, rec.Body)
			}
		})
	}
}

func TestAWellFormedHostIsNamedInTheCard(t *testing.T) {
	t.Parallel()
	routes, err := carded(weatherCard).Routes(fastmcp.HostOriginProtection(false))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"example.com":      "http://example.com/mcp",
		"example.com:8443": "http://example.com:8443/mcp",
		"example.com:1":    "http://example.com:1/mcp",
		"10.0.0.1:65535":   "http://10.0.0.1:65535/mcp",
		"[::1]":            "http://[::1]/mcp",
		"[::1]:8000":       "http://[::1]:8000/mcp",
	}
	for host, want := range cases {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/mcp/server-card", nil)
			req.Host = host
			req.Header.Set("X-Forwarded-Host", "evil.example")
			req.Header.Set("X-Forwarded-Proto", "https")
			rec := httptest.NewRecorder()

			routes.ServeHTTP(rec, req)

			if !strings.Contains(rec.Body.String(), `"url":"`+want+`"`) {
				t.Fatalf("got %d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestACardServedOverTLSNamesHTTPS(t *testing.T) {
	t.Parallel()
	routes, err := carded(weatherCard).Routes()
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewTLSServer(routes)
	t.Cleanup(web.Close)
	client := web.Client()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, web.URL+"/mcp/server-card", nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var card fastmcp.ServerCard

	if err := json.NewDecoder(resp.Body).Decode(&card); err != nil || card.Remotes[0].URL != web.URL+"/mcp" {
		t.Fatalf("got %+v, %v", card, err)
	}
}

func TestACardConfigurationThatCannotMakeAValidCardFailsBeforeServing(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		cfg  fastmcp.ServerCardConfig
		path string
		want string
	}{
		"name":          {fastmcp.ServerCardConfig{Name: "weather", Description: "Forecasts."}, "/mcp", "fastmcp: server card name: it must be a namespace, a slash, and a name, such as com.example/weather"},
		"description":   {fastmcp.ServerCardConfig{Name: "com.example/weather"}, "/mcp", "fastmcp: server card description: it must have 1 to 100 characters"},
		"url":           {fastmcp.ServerCardConfig{Name: "com.example/weather", Description: "Forecasts.", URL: "/mcp"}, "/mcp", "fastmcp: server card remotes.url: it must start with http://, https://, or a {variable}, and have no spaces"},
		"endpoint path": {weatherCard, "/api/server-card/", `fastmcp: the MCP endpoint's path "/api/server-card/" ends in /server-card, which its Server Card needs`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := carded(c.cfg)
			stopped, stop := context.WithCancel(t.Context())
			stop()

			_, err := s.Routes(fastmcp.MCPPath(c.path))
			runErr := s.Run(stopped, fastmcp.WithListener(listen(t)), fastmcp.WithHandlerOptions(fastmcp.MCPPath(c.path)))

			if err == nil || err.Error() != c.want || runErr == nil || runErr.Error() != c.want {
				t.Fatalf("got %v and %v", err, runErr)
			}
		})
	}
}
