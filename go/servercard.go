package fastmcp

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ServerCardSchemaURL is the JSON Schema URI that every Server Card names
// in its $schema.
const ServerCardSchemaURL = "https://static.modelcontextprotocol.io/schemas/v1/server-card.schema.json"

// ServerCardMediaType is the media type of a Server Card.
const ServerCardMediaType = "application/mcp-server-card+json"

// A ServerCard is the static document that describes one remote MCP server
// before a client connects (SEP-2127): its identity, its HTTP endpoints,
// and the protocol versions it speaks, and nothing about its tools,
// resources, or prompts. The fields are the Server Card extension's, in
// the shape of its schema.ts, and encode to its JSON names. Empty optional
// fields are left out of the JSON.
type ServerCard struct {
	// Schema is always [ServerCardSchemaURL].
	Schema string `json:"$schema"`
	// Name is the server's name in reverse-DNS form, such as
	// com.example/weather.
	Name string `json:"name"`
	// Version is the server's version, the one server/discover reports.
	Version string `json:"version"`
	// Description says what the server does, in at most 100 characters.
	Description string `json:"description"`
	// Title is a name for display, at most 100 characters.
	Title string `json:"title,omitempty"`
	// WebsiteURL is the server's home page or documentation.
	WebsiteURL string `json:"websiteUrl,omitempty"`
	// Repository is where the server's source code is.
	Repository *ServerCardRepository `json:"repository,omitempty"`
	// Icons are the icons a client can show.
	Icons []ServerCardIcon `json:"icons,omitempty"`
	// Remotes are the HTTP endpoints that serve the server.
	Remotes []ServerCardRemote `json:"remotes,omitempty"`
	// Meta holds vendor data under reverse-DNS keys.
	Meta map[string]any `json:"_meta,omitempty"`
}

// A ServerCardRepository is the source repository of a server.
type ServerCardRepository struct {
	// URL is the repository's URL.
	URL string `json:"url"`
	// Source is the hosting service, such as github.
	Source string `json:"source"`
	// Subfolder is the path to the server inside a monorepo.
	Subfolder string `json:"subfolder,omitempty"`
	// ID is the hosting service's identifier for the repository.
	ID string `json:"id,omitempty"`
}

// A ServerCardIcon is an icon a client can show for the server.
type ServerCardIcon struct {
	// Src is an http, https, or data: URI.
	Src string `json:"src"`
	// MIMEType is the media type, when the URI does not give it.
	MIMEType string `json:"mimeType,omitempty"`
	// Sizes are the sizes the icon suits, as 48x48 or any.
	Sizes []string `json:"sizes,omitempty"`
	// Theme is light or dark: the background the icon is drawn for.
	Theme string `json:"theme,omitempty"`
}

// A ServerCardRemote is one HTTP endpoint that serves the server.
type ServerCardRemote struct {
	// Type is the transport: streamable-http, or sse for the legacy
	// HTTP+SSE transport.
	Type string `json:"type"`
	// URL is the endpoint's URL, or a template with {variable}
	// placeholders.
	URL string `json:"url"`
	// Headers are the headers the endpoint requires or accepts.
	Headers []ServerCardKeyValueInput `json:"headers,omitempty"`
	// Variables describe the variables that the URL's placeholders name.
	Variables map[string]ServerCardInput `json:"variables,omitempty"`
	// SupportedProtocolVersions are the protocol versions the endpoint
	// speaks, the ones server/discover reports as supportedVersions.
	SupportedProtocolVersions []string `json:"supportedProtocolVersions,omitempty"`
	// ExtensionsInfo holds information that an extension defines for this
	// endpoint, by extension identifier. An entry does not say the server
	// supports the extension.
	ExtensionsInfo map[string]map[string]any `json:"extensionsInfo,omitempty"`
}

// A ServerCardInput is a value that a client supplies or that the card
// presets.
type ServerCardInput struct {
	// Description says what the value is for.
	Description string `json:"description,omitempty"`
	// IsRequired is whether the connection needs it.
	IsRequired bool `json:"isRequired,omitempty"`
	// IsSecret is whether it is a secret.
	IsSecret bool `json:"isSecret,omitempty"`
	// Format is how to read it: string, number, boolean, or filepath.
	Format string `json:"format,omitempty"`
	// Default is the value to use when the user gives none.
	Default string `json:"default,omitempty"`
	// Placeholder is an example of the expected form.
	Placeholder string `json:"placeholder,omitempty"`
	// Value is a fixed value the user cannot change.
	Value string `json:"value,omitempty"`
	// Choices are the values the user may pick from.
	Choices []string `json:"choices,omitempty"`
}

// A ServerCardKeyValueInput is a named [ServerCardInput], used for an HTTP
// header.
type ServerCardKeyValueInput struct {
	// Name is the header's name.
	Name string `json:"name"`
	ServerCardInput
	// Variables describe the variables that {placeholders} in the value
	// name.
	Variables map[string]ServerCardInput `json:"variables,omitempty"`
}

// A ServerCardConfig is the part of a [ServerCard] that a server cannot
// work out for itself. [WithServerCard] publishes the card it describes.
//
// The server fills in the rest from what server/discover reports, on every
// request: the card's version is the server's version, and its one remote
// is a streamable-http endpoint whose supportedProtocolVersions are the
// versions the server speaks. The remote's URL is URL, or, when URL is
// empty, the URL that the request for the card used.
type ServerCardConfig struct {
	// Name is the server's name in reverse-DNS form, such as
	// com.example/weather. Required.
	Name string
	// Description says what the server does, in 1 to 100 characters.
	// Required.
	Description string
	// Title is a name for display.
	Title string
	// WebsiteURL is the server's home page or documentation.
	WebsiteURL string
	// Repository is where the server's source code is.
	Repository *ServerCardRepository
	// Icons are the icons a client can show.
	Icons []ServerCardIcon
	// URL is the public URL of the MCP endpoint, such as
	// https://example.com/mcp, which may hold {variable} placeholders.
	// Without it, the card names the request's scheme as the server sees
	// it and its Host header, which must be a host with an optional port
	// or the request for the card gets 400 Bad Request. Set it on a server
	// that a proxy fronts or that binds a public address, because a client
	// connects to the URL the card names, and caches the card;
	// X-Forwarded-* headers are ignored, because the server cannot tell a
	// trusted proxy from a client.
	URL string
	// Headers are the headers the endpoint requires or accepts, so that a
	// client can ask its user for their values.
	Headers []ServerCardKeyValueInput
	// Variables describe the variables that the {placeholders} in URL and
	// in the headers' values stand for.
	Variables map[string]ServerCardInput
	// ExtensionsInfo holds information that an extension defines for this
	// endpoint, such as the keys that verify its webhooks, by extension
	// identifier.
	ExtensionsInfo map[string]map[string]any
	// Meta holds vendor data under reverse-DNS keys.
	Meta map[string]any
}

// WithServerCard publishes a Server Card at the MCP endpoint's path plus
// /server-card, such as /mcp/server-card, so that a client or a registry
// can read the server's identity and endpoint with one GET before it
// connects. [Server.Run] serves it, and [Server.Routes] returns it for a
// program that mounts [Server.Handler] itself.
//
// Reading the card needs no bearer token, even when the server has an
// auth provider, and its response lets a page on any origin read it. It
// gets Python FastMCP's Host and Origin checks, without the check that an
// Origin names the Host, as reading protected resource metadata does.
// Serving returns an error when card cannot make a valid [ServerCard], and
// when the endpoint's path itself ends in /server-card.
func WithServerCard(card ServerCardConfig) ServerOption {
	return func(c *serverConfig) {
		c.setup = append(c.setup, func(s *Server) {
			s.http.mu.Lock()
			defer s.http.mu.Unlock()
			s.http.card = &card
		})
	}
}

// card returns the card that c describes for a server at version that
// speaks versions, naming endpoint when c sets no URL.
func (c ServerCardConfig) card(version string, versions []string, endpoint string) ServerCard {
	return ServerCard{
		Schema:      ServerCardSchemaURL,
		Name:        c.Name,
		Version:     version,
		Description: c.Description,
		Title:       c.Title,
		WebsiteURL:  c.WebsiteURL,
		Repository:  c.Repository,
		Icons:       c.Icons,
		Remotes: []ServerCardRemote{{
			Type:                      "streamable-http",
			URL:                       cmp.Or(c.URL, endpoint),
			Headers:                   c.Headers,
			Variables:                 c.Variables,
			SupportedProtocolVersions: slices.Clone(versions),
			ExtensionsInfo:            c.ExtensionsInfo,
		}},
		Meta: c.Meta,
	}
}

// Validate checks the constraints of the Server Card extension's
// schema.json: the $schema value, the shape and length of the name,
// description, and title, a version that is not a range, the form of each
// URI, each remote's URL and type, the keys of its extensionsInfo, and the
// values of the fields that take one of a few words. It returns the first
// constraint the card breaks.
func (c ServerCard) Validate() error {
	checks := []func() error{
		func() error {
			return cardRule(c.Schema == ServerCardSchemaURL, "$schema", "it must be "+ServerCardSchemaURL)
		},
		func() error { return cardName(c.Name) },
		func() error { return cardVersion(c.Version) },
		func() error { return cardLength(c.Description, "description") },
		func() error {
			return cardRule(c.Title == "" || runesWithin(c.Title, 1, 100), "title", "it must have at most 100 characters")
		},
		func() error {
			return cardRule(c.WebsiteURL == "" || cardURI(c.WebsiteURL), "websiteUrl", "it must be a URI")
		},
		func() error { return cardRepository(c.Repository) },
	}
	for _, icon := range c.Icons {
		checks = append(checks, func() error { return cardIcon(icon) })
	}
	for _, remote := range c.Remotes {
		checks = append(checks, func() error { return cardRemote(remote) })
	}
	for _, check := range checks {
		if err := check(); err != nil {
			return err
		}
	}
	return nil
}

// cardRule returns an error naming field when ok is false.
func cardRule(ok bool, field, reason string) error {
	if ok {
		return nil
	}
	return fmt.Errorf("fastmcp: server card %s: %s", field, reason)
}

func runesWithin(text string, least, most int) bool {
	n := utf8.RuneCountInString(text)
	return n >= least && n <= most
}

func cardLength(text, field string) error {
	return cardRule(runesWithin(text, 1, 100), field, "it must have 1 to 100 characters")
}

func cardName(name string) error {
	if err := cardRule(runesWithin(name, 3, 200), "name", "it must have 3 to 200 characters"); err != nil {
		return err
	}
	namespace, local, found := strings.Cut(name, "/")
	shaped := found && namespace != "" && local != "" &&
		strings.IndexFunc(namespace, func(r rune) bool { return !isASCIIAlnum(r) && r != '.' && r != '-' }) < 0 &&
		strings.IndexFunc(local, func(r rune) bool { return !isASCIIAlnum(r) && r != '.' && r != '_' && r != '-' }) < 0
	return cardRule(shaped, "name", "it must be a namespace, a slash, and a name, such as com.example/weather")
}

func isASCIIAlnum(r rune) bool {
	return r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

func cardVersion(version string) error {
	if err := cardRule(len(version) >= 1 && len(version) <= 255, "version", "it must have 1 to 255 characters"); err != nil {
		return err
	}
	isRange := strings.ContainsAny(version[:1], "^~<>=") ||
		strings.ContainsFunc(version, unicode.IsSpace) ||
		strings.Contains(version, "*") ||
		slices.ContainsFunc(strings.Split(version, "."), func(part string) bool { return strings.EqualFold(part, "x") })
	return cardRule(!isRange, "version", "it must be a version, not a range")
}

// cardURI reports whether text has a scheme, a colon, and something after
// it, with no whitespace.
func cardURI(text string) bool {
	scheme, rest, found := strings.Cut(text, ":")
	return found && scheme != "" && rest != "" && !strings.ContainsFunc(text, unicode.IsSpace)
}

func cardRepository(r *ServerCardRepository) error {
	if r == nil {
		return nil
	}
	if err := cardRule(cardURI(r.URL), "repository.url", "it must be a URI"); err != nil {
		return err
	}
	return cardRule(r.Source != "", "repository.source", "it must not be empty")
}

func cardIcon(icon ServerCardIcon) error {
	if err := cardRule(cardURI(icon.Src), "icons.src", "it must be a URI"); err != nil {
		return err
	}
	return cardRule(slices.Contains([]string{"", "light", "dark"}, icon.Theme), "icons.theme", "it must be light or dark")
}

// cardRemoteURL reports whether url is http:// or https:// and more, or starts
// with a {variable} placeholder, with no whitespace.
func cardRemoteURL(url string) bool {
	rest, absolute := strings.CutPrefix(url, "http://")
	if !absolute {
		rest, absolute = strings.CutPrefix(url, "https://")
	}
	absolute = absolute && rest != ""
	placeholder := false
	if inner, ok := strings.CutPrefix(url, "{"); ok {
		name, _, closed := strings.Cut(inner, "}")
		placeholder = closed && name != "" && !isASCIIDigit(rune(name[0])) &&
			strings.IndexFunc(name, func(r rune) bool { return !isASCIIAlnum(r) && r != '_' }) < 0
	}
	return (absolute || placeholder) && !strings.ContainsFunc(url, unicode.IsSpace)
}

func isASCIIDigit(r rune) bool { return r >= '0' && r <= '9' }

func cardRemote(remote ServerCardRemote) error {
	if err := cardRule(slices.Contains([]string{"streamable-http", "sse"}, remote.Type), "remotes.type", "it must be streamable-http or sse"); err != nil {
		return err
	}
	if err := cardRule(cardRemoteURL(remote.URL), "remotes.url", "it must start with http://, https://, or a {variable}, and have no spaces"); err != nil {
		return err
	}
	inputs := slices.Collect(maps.Values(remote.Variables))
	for _, header := range remote.Headers {
		if err := cardRule(header.Name != "", "remotes.headers.name", "it must not be empty"); err != nil {
			return err
		}
		inputs = append(inputs, header.ServerCardInput)
		inputs = slices.AppendSeq(inputs, maps.Values(header.Variables))
	}
	for _, input := range inputs {
		if err := cardRule(slices.Contains([]string{"", "string", "number", "boolean", "filepath"}, input.Format), "format", "it must be string, number, boolean, or filepath"); err != nil {
			return err
		}
	}
	keyed := !slices.ContainsFunc(slices.Collect(maps.Keys(remote.ExtensionsInfo)), func(key string) bool { return !strings.Contains(key, "/") })
	return cardRule(keyed, "remotes.extensionsInfo", "each key must have a prefix, such as io.modelcontextprotocol/events")
}
