package client

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// An EventType is an event a server offers, as events/list describes it.
type EventType struct {
	// Name is what a subscription names.
	Name string `json:"name"`
	// Description says what the event means and when it happens.
	Description string `json:"description,omitempty"`
	// Delivery lists how the server delivers the event: "poll", "push",
	// or "webhook".
	Delivery []string `json:"delivery"`
	// InputSchema is the JSON Schema of a subscription's arguments, or
	// nil.
	InputSchema map[string]any `json:"inputSchema,omitempty"`
	// PayloadSchema is the JSON Schema of an event's data, or nil.
	PayloadSchema map[string]any `json:"payloadSchema,omitempty"`
	// Meta is the event type's _meta, or nil.
	Meta map[string]any `json:"_meta,omitempty"`
}

type listEventsParams struct {
	mcp.ParamsBase
	Cursor string `json:"cursor,omitempty"`
}

type listEventsResult struct {
	mcp.ResultBase
	Events     []*EventType `json:"events"`
	NextCursor string       `json:"nextCursor,omitempty"`
}

// maxEventListPages is how many pages of events/list [Client.ListEvents]
// reads, as Python FastMCP's list_events does by default.
var maxEventListPages = 250

// ListEvents returns every event type the server offers, reading every
// page of events/list, as Python FastMCP's list_events does. Like Python
// FastMCP, it drops an event type whose input schema has an x-mcp-header
// annotation the transport rules forbid, and logs a warning, and it
// records which arguments of each type travel in Mcp-Param headers, for
// [Client.SubscribeEvents] to send. It needs [WithEventsExtension] and a
// server that advertises the events extension, and returns an error that
// wraps [ErrEventsNotNegotiated] otherwise.
func (c *Client) ListEvents(ctx context.Context) ([]*EventType, error) {
	if err := c.requireEvents("ListEvents"); err != nil {
		return nil, err
	}
	var all []*EventType
	cursor := ""
	for range maxEventListPages {
		res, err := mcp.CallCustomMethod[*listEventsParams, *listEventsResult](ctx, c.session, "events/list", &listEventsParams{Cursor: cursor})
		if err != nil {
			return nil, err
		}
		for _, et := range res.Events {
			if reason := invalidHeaderAnnotation(et.InputSchema); reason != "" {
				c.logger.Warn("dropping an event type with an invalid x-mcp-header", "event", et.Name, "reason", reason)
				continue
			}
			c.setParamHeaders(et.Name, paramHeaderMap(et.InputSchema))
			all = append(all, et)
		}
		if res.NextCursor == "" || res.NextCursor == cursor {
			return all, nil
		}
		cursor = res.NextCursor
	}
	return nil, fmt.Errorf("client: ListEvents: the server has more than %d pages of event types", maxEventListPages)
}

// requireEvents returns an error unless the client and the server both
// declared the events extension.
func (c *Client) requireEvents(method string) error {
	if !c.events {
		return fmt.Errorf("client: %s: the client did not declare the events extension; pass WithEventsExtension: %w", method, ErrEventsNotNegotiated)
	}
	caps := cmp.Or(c.session.InitializeResult().Capabilities, &mcp.ServerCapabilities{})
	if _, ok := caps.Extensions[eventsExtensionID]; !ok {
		return fmt.Errorf("client: %s: the server does not advertise the events extension: %w", method, ErrEventsNotNegotiated)
	}
	return nil
}

// offersPush lists the server's event types, and reports whether name
// offers push delivery, as Python FastMCP chooses a subscription's
// delivery.
func (c *Client) offersPush(ctx context.Context, name string) (bool, error) {
	types, err := c.ListEvents(ctx)
	if err != nil {
		return false, err
	}
	for _, et := range types {
		if et.Name == name && slices.Contains(et.Delivery, "push") {
			return true, nil
		}
	}
	return false, nil
}

// A paramHeader is an argument, at path in the arguments, that travels in
// the header Mcp-Param-<token>.
type paramHeader struct {
	path  []string
	token string
}

func (c *Client) setParamHeaders(name string, headers []paramHeader) {
	c.eventsMu.Lock()
	defer c.eventsMu.Unlock()
	if c.paramHeaders == nil {
		c.paramHeaders = map[string][]paramHeader{}
	}
	c.paramHeaders[name] = headers
}

// eventHeaders returns the headers of an events/stream or events/poll
// request for the event name with args: Mcp-Name, and the Mcp-Param
// headers the last listing named, as Python FastMCP sends them.
func (c *Client) eventHeaders(name string, args map[string]any) http.Header {
	header := http.Header{"Mcp-Name": {encodeHeaderValue(name)}}
	c.eventsMu.Lock()
	defer c.eventsMu.Unlock()
	for _, ph := range c.paramHeaders[name] {
		if value, ok := renderHeaderScalar(valueAt(args, ph.path)); ok {
			header.Set("Mcp-Param-"+ph.token, encodeHeaderValue(value))
		}
	}
	return header
}

// valueAt returns the value at path in args, or nil.
func valueAt(args map[string]any, path []string) any {
	var node any = args
	for _, key := range path {
		m, ok := node.(map[string]any)
		if !ok {
			return nil
		}
		node = m[key]
	}
	return node
}

// renderHeaderScalar returns value as a header carries it, as Python
// FastMCP renders it: a boolean as true or false, a string as it is, and
// a number as JSON writes it.
func renderHeaderScalar(value any) (string, bool) {
	switch v := value.(type) {
	case bool:
		return strconv.FormatBool(v), true
	case string:
		return v, true
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, json.Number:
		b, err := json.Marshal(v)
		return string(b), err == nil
	}
	return "", false
}

var (
	headerSafe     = regexp.MustCompile(`^[\x20-\x7E]*$`)
	base64Sentinel = regexp.MustCompile(`^=\?base64\?.*\?=$`)
)

// encodeHeaderValue returns value as Python FastMCP sends it in a header:
// as it is when it is printable ASCII without whitespace at either end,
// and wrapped as =?base64?...?= otherwise, or when it already looks
// wrapped.
func encodeHeaderValue(value string) string {
	if headerSafe.MatchString(value) && value == strings.TrimSpace(value) && !base64Sentinel.MatchString(value) {
		return value
	}
	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(value)) + "?="
}
