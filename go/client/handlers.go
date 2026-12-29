package client

import (
	"context"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ErrSubscribeUnsupported is returned by [Client.Subscribe] when the server
// does not advertise resources with subscribe.
var ErrSubscribeUnsupported = errors.New("the server does not advertise resources.subscribe")

// WithToolListChanged sets the handler called when the server's list of
// tools changes. The client opens a subscription for these notifications
// when the server advertises tools with listChanged.
func WithToolListChanged(h func(context.Context, *mcp.ToolListChangedRequest)) Option {
	return func(s *settings) { s.sdk.ToolListChangedHandler = h }
}

// WithPromptListChanged sets the handler called when the server's list of
// prompts changes, as [WithToolListChanged] does for tools.
func WithPromptListChanged(h func(context.Context, *mcp.PromptListChangedRequest)) Option {
	return func(s *settings) { s.sdk.PromptListChangedHandler = h }
}

// WithResourceListChanged sets the handler called when the server's list
// of resources or resource templates changes, as [WithToolListChanged]
// does for tools.
func WithResourceListChanged(h func(context.Context, *mcp.ResourceListChangedRequest)) Option {
	return func(s *settings) { s.sdk.ResourceListChangedHandler = h }
}

// WithResourceUpdated sets the handler called when a resource the client
// subscribed to with [Client.Subscribe] changes.
func WithResourceUpdated(h func(context.Context, *mcp.ResourceUpdatedNotificationRequest)) Option {
	return func(s *settings) { s.sdk.ResourceUpdatedHandler = h }
}

// WithCapabilities sets the capabilities the client declares, for ones
// that no other option implies. A handler option ([WithSamplingHandler],
// [WithSamplingToolsHandler], [WithElicitationHandler], [WithRoots]) declares its
// capability only when caps leaves it unset, so a value in caps wins; the
// one addition inside a value is the tools of sampling, which
// [WithSamplingToolsHandler] fills in when caps declares sampling without it. The
// client works on a copy, and does not change caps.
func WithCapabilities(caps *mcp.ClientCapabilities) Option {
	return func(s *settings) { s.sdk.Capabilities = caps }
}

// WithClientOptions changes any field of the SDK's client options that no
// other option sets, such as Logger or KeepAlive. It runs before the
// other options' effects on capabilities are applied, so use
// [WithCapabilities] for those.
func WithClientOptions(change func(*mcp.ClientOptions)) Option {
	return func(s *settings) { change(&s.sdk) }
}

// WithMiddleware adds middleware around every request and notification
// the client sends, outside the middleware of the client's other options.
// Middleware given earlier runs first.
func WithMiddleware(m ...mcp.Middleware) Option {
	return func(s *settings) { s.middleware = append(s.middleware, m...) }
}

// Subscribe asks the server to notify the [WithResourceUpdated] handler
// when the resource at uri changes. It returns at once; the subscription
// lasts until [Client.Unsubscribe] or [Client.Close], or until the server
// ends it, after which a new call subscribes again. It returns an error
// when the server does not advertise resources with subscribe, because the
// server would otherwise drop the subscription without saying so.
func (c *Client) Subscribe(ctx context.Context, uri string) error {
	if caps := c.Capabilities(); caps == nil || caps.Resources == nil || !caps.Resources.Subscribe {
		return ErrSubscribeUnsupported
	}
	if c.listen.lapse(uri) {
		// The SDK may still count the ended stream as the subscription,
		// when this runs from the [WithListenEnded] handler, and would
		// then not open a new one.
		_ = c.session.Unsubscribe(ctx, &mcp.UnsubscribeParams{URI: uri})
	}
	return c.session.Subscribe(ctx, &mcp.SubscribeParams{URI: uri})
}

// Unsubscribe ends the subscription [Client.Subscribe] made for uri. It
// does nothing when there is none.
func (c *Client) Unsubscribe(ctx context.Context, uri string) error {
	return c.session.Unsubscribe(ctx, &mcp.UnsubscribeParams{URI: uri})
}

// Complete asks the server for completions of the argument name, whose
// value so far is value, in the prompt or resource template that ref names.
// resolved holds the values already chosen for the other arguments, and may
// be nil.
func (c *Client) Complete(ctx context.Context, ref *mcp.CompleteReference, name, value string, resolved map[string]string) (*mcp.CompleteResult, error) {
	params := &mcp.CompleteParams{
		Ref:      ref,
		Argument: mcp.CompleteParamsArgument{Name: name, Value: value},
	}
	if resolved != nil {
		params.Context = &mcp.CompleteContext{Arguments: resolved}
	}
	return c.session.Complete(ctx, params)
}
