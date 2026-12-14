package fastmcp

import (
	"context"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A subscription is one subscriptions/listen stream's subscription to a
// resource: the stream's session, the URI, and the context of the listen
// request, which holds the caller's token and the chain state that auth
// checks read. The SDK starts and ends a listen's subscriptions with the
// same context, which identifies it.
type subscription struct {
	session *mcp.ServerSession
	uri     string
	ctx     context.Context //nolint:containedctx // the listen's context identifies its subscription; see above
}

// acceptSubscription is the SDK's subscribe hook. It accepts every URI,
// because a template's resources are not listed and a resource can appear
// later, and because refusing the URIs a caller may not read, and not the
// URIs nothing serves, would tell the caller which of them exist. It
// records the subscription, so [Server.NotifyResourceUpdated] can leave
// out the subscribers that may not read the resource.
func (s *Server) acceptSubscription(ctx context.Context, req *mcp.SubscribeRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.subscriptions == nil {
		s.subscriptions = map[subscription]int{}
	}
	s.subscriptions[subscription{req.Session, req.Params.URI, ctx}]++
	return nil
}

// endSubscription is the SDK's unsubscribe hook. It forgets what
// acceptSubscription recorded.
func (s *Server) endSubscription(ctx context.Context, req *mcp.UnsubscribeRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := subscription{req.Session, req.Params.URI, ctx}
	if s.subscriptions[key]--; s.subscriptions[key] <= 0 {
		delete(s.subscriptions, key)
	}
	return nil
}

// notifySubscribers sends a resource-updated notification for uri to each
// session subscribed to it whose every listen on uri may read it, as
// [Server.readCheck] decides with the context of the listen. The checks run
// at each notification, so a component's checks apply as they stand then.
func (s *Server) notifySubscribers(ctx context.Context, uri string) error {
	s.mu.Lock()
	listens := map[*mcp.ServerSession][]context.Context{}
	for sub := range s.subscriptions {
		if sub.uri == uri {
			listens[sub.session] = append(listens[sub.session], sub.ctx)
		}
	}
	s.mu.Unlock()
	var errs []error
	for session, contexts := range listens {
		allowed := true
		for _, listen := range contexts {
			mayRead := s.readCheck(s.asAlias(listen, uri), s.currentProviders())
			allowed = allowed && mayRead(uri)
		}
		if allowed {
			errs = append(errs, session.NotifyResourceUpdated(ctx, &mcp.ResourceUpdatedNotificationParams{URI: uri}))
		}
	}
	return errors.Join(errs...)
}
