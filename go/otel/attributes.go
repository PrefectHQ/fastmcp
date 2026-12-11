package otel

import (
	"context"
	"reflect"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// The attribute keys Python FastMCP sets, from the OpenTelemetry MCP,
// gen_ai, RPC, network, and enduser conventions and its own fastmcp.*.
const (
	keySeam              = attribute.Key("fastmcp.span.seam")
	keyMethod            = attribute.Key("mcp.method.name")
	keyServerName        = attribute.Key("fastmcp.server.name")
	keyProtocolVersion   = attribute.Key("mcp.protocol.version")
	keyRequestID         = attribute.Key("jsonrpc.request.id")
	keyNetworkTransport  = attribute.Key("network.transport")
	keyNetworkProtocol   = attribute.Key("network.protocol.name")
	keyNetworkVersion    = attribute.Key("network.protocol.version")
	keyUserID            = attribute.Key("enduser.id")
	keyUserScope         = attribute.Key("enduser.scope")
	keyUserPseudoID      = attribute.Key("enduser.pseudo.id")
	keyComponentType     = attribute.Key("fastmcp.component.type")
	keyComponentKey      = attribute.Key("fastmcp.component.key")
	keyResourceURI       = attribute.Key("mcp.resource.uri")
	keyToolName          = attribute.Key("gen_ai.tool.name")
	keyOperationName     = attribute.Key("gen_ai.operation.name")
	keyPromptName        = attribute.Key("gen_ai.prompt.name")
	keyProviderType      = attribute.Key("fastmcp.provider.type")
	keyOriginalName      = attribute.Key("fastmcp.delegate.original_name")
	keyOriginalURI       = attribute.Key("fastmcp.delegate.original_uri")
	keyOriginalTemplate  = attribute.Key("fastmcp.delegate.original_uri_template")
	providerLocal        = "LocalProvider"
	providerMounted      = "FastMCPProvider"
	keyErrorType         = attribute.Key("error.type")
	keyResponseStatus    = attribute.Key("rpc.response.status_code")
	keyRPCStatus         = attribute.Key("rpc.status_code")
	keyLinkKind          = attribute.Key("fastmcp.link.kind")
	keyExceptionType     = attribute.Key("exception.type")
	keyExceptionMessage  = attribute.Key("exception.message")
	operationExecuteTool = "execute_tool"
	linkKindHTTPAmbient  = "http_ambient"
)

// transportHTTP and transportStdio are what fastmcp.Transport returns
// for the two network transports.
const (
	transportHTTP  = "streamable-http"
	transportStdio = "stdio"
)

// requestAttributes appends the attributes every server span of the
// request in ctx carries, Python's get_protocol_span_attributes and
// get_auth_span_attributes. Python's get_session_span_attributes adds
// mcp.session.id, which a 2026-07-28 request does not have: Python makes
// up a new ID for each request, and this package sets none.
func requestAttributes(ctx context.Context, req mcp.Request, attrs []attribute.KeyValue) []attribute.KeyValue {
	version, ok := metaOf(req)[mcp.MetaKeyProtocolVersion].(string)
	if !ok {
		version = fastmcp.ProtocolVersion(ctx)
	}
	attrs = append(attrs, keyProtocolVersion.String(version))
	if id := fastmcp.RequestID(ctx); id != "" {
		attrs = append(attrs, keyRequestID.String(id))
	}
	attrs = networkAttributes(ctx, attrs)
	if token, ok := fastmcp.AccessToken(ctx); ok {
		if user := userOf(token); user != "" {
			attrs = append(attrs, keyUserID.String(user))
		}
		if len(token.Scopes) > 0 {
			attrs = append(attrs, keyUserScope.String(strings.Join(token.Scopes, " ")))
		}
	}
	return attrs
}

// networkAttributes appends the network.* attributes of the request's
// transport: tcp and the HTTP version over HTTP, pipe over stdio, and
// none in memory.
func networkAttributes(ctx context.Context, attrs []attribute.KeyValue) []attribute.KeyValue {
	switch fastmcp.Transport(ctx) {
	case transportHTTP:
		attrs = append(attrs, keyNetworkTransport.String("tcp"), keyNetworkProtocol.String("http"))
		if version := fastmcp.HTTPVersion(ctx); version != "" {
			attrs = append(attrs, keyNetworkVersion.String(version))
		}
	case transportStdio:
		attrs = append(attrs, keyNetworkTransport.String("pipe"))
	}
	return attrs
}

// userOf returns the identity a token names: its subject, or else the
// client it was issued to.
func userOf(token *fastmcp.VerifiedToken) string {
	if token.Subject != "" {
		return token.Subject
	}
	return token.ClientID
}

// metaOf returns the _meta of req's params, or nil when it has no params.
// It reads the request's own map, where fastmcp.RequestMeta returns a
// copy, so it costs nothing per request; the caller must not change it.
func metaOf(req mcp.Request) map[string]any {
	params := req.GetParams()
	// A request without params holds a nil pointer of its params type,
	// whose GetMeta would dereference it.
	if params == nil || reflect.ValueOf(params).IsNil() {
		return nil
	}
	return params.GetMeta()
}
