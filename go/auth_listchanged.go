package fastmcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// listChangeMethods maps each list-changed notification to the list
// methods whose answers it announces a change in.
var listChangeMethods = map[string][]string{
	"notifications/tools/list_changed":     {"tools/list"},
	"notifications/prompts/list_changed":   {"prompts/list"},
	"notifications/resources/list_changed": {"resources/list", "resources/templates/list"},
}

// changeNotifications maps each list in a change set to its list-changed
// notification.
var changeNotifications = map[changeSet]string{
	toolsChanged:     "notifications/tools/list_changed",
	promptsChanged:   "notifications/prompts/list_changed",
	resourcesChanged: "notifications/resources/list_changed",
}

// listRequests builds a list request of each method for a listener.
var listRequests = map[string]func(*mcp.ServerSession, *mcp.RequestExtra) mcp.Request{
	"tools/list": func(s *mcp.ServerSession, e *mcp.RequestExtra) mcp.Request {
		return &mcp.ListToolsRequest{Session: s, Extra: e, Params: &mcp.ListToolsParams{}}
	},
	"prompts/list": func(s *mcp.ServerSession, e *mcp.RequestExtra) mcp.Request {
		return &mcp.ListPromptsRequest{Session: s, Extra: e, Params: &mcp.ListPromptsParams{}}
	},
	"resources/list": func(s *mcp.ServerSession, e *mcp.RequestExtra) mcp.Request {
		return &mcp.ListResourcesRequest{Session: s, Extra: e, Params: &mcp.ListResourcesParams{}}
	},
	"resources/templates/list": func(s *mcp.ServerSession, e *mcp.RequestExtra) mcp.Request {
		return &mcp.ListResourceTemplatesRequest{Session: s, Extra: e, Params: &mcp.ListResourceTemplatesParams{}}
	},
}

// listens holds the subscriptions/listen streams that may hear of list
// changes, how many times each list change was announced with a Notify
// method, and how many times each of the server's own components was
// registered.
type listens struct {
	mu        sync.Mutex
	open      map[listenKey]*listener
	announced map[string]uint64
	revisions map[componentKey]uint64
}

// registered records that the server registered its own components of
// kind at keys again. A component replaced by one that lists the same is
// still a change to the listeners that see it.
func (l *listens) registered(kind string, keys ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.revisions == nil {
		l.revisions = map[componentKey]uint64{}
	}
	for _, key := range keys {
		l.revisions[componentKey{kind, key}]++
	}
}

// revisionsOf returns the registration count of each component in a
// list result, in the order the list gives them. A versioned component
// counts the registrations of the version listed, so that registering or
// removing a version the caller may not use changes nothing it sees.
func (l *listens) revisionsOf(res mcp.Result) []uint64 {
	var keys []componentKey
	switch r := res.(type) {
	case *mcp.ListToolsResult:
		for _, t := range r.Tools {
			keys = append(keys, componentKey{"tool", revisionKey(t.Name, t.Meta)})
		}
	case *mcp.ListPromptsResult:
		for _, p := range r.Prompts {
			keys = append(keys, componentKey{"prompt", revisionKey(p.Name, p.Meta)})
		}
	case *mcp.ListResourcesResult:
		for _, r := range r.Resources {
			keys = append(keys, componentKey{"resource", revisionKey(r.URI, r.Meta)})
		}
	case *mcp.ListResourceTemplatesResult:
		for _, t := range r.ResourceTemplates {
			keys = append(keys, componentKey{"resource template", revisionKey(t.URITemplate, t.Meta)})
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	revisions := make([]uint64, len(keys))
	for i, k := range keys {
		revisions[i] = l.revisions[k]
	}
	return revisions
}

// revisionKey returns the key that registrations of a component are
// counted under: its key, and for a versioned one, its version.
func revisionKey(key string, meta mcp.Meta) string {
	if v := ComponentVersion(meta); v != "" {
		return key + "@" + v
	}
	return key
}

// A listenKey names one subscriptions/listen stream: its session and the
// ID of its request, which the SDK puts in each notification it sends on
// the stream.
type listenKey struct {
	session *mcp.ServerSession
	id      string
}

// A listener is one subscriptions/listen stream, and what it last saw of
// each list it listens to.
type listener struct {
	// view returns a digest of the answer to a list method, as the
	// caller who opened the stream gets it, and of how many times each
	// component in it was registered.
	view func(method string) [sha256.Size]byte

	mu        sync.Mutex
	seen      map[string][sha256.Size]byte
	announced map[string]uint64
}

// listen serves a subscriptions/listen request, and records the stream
// for the time it is open, so that screenListChanges can leave out the
// changes its caller may not see. Over stdio every check passes, so there
// is nothing to screen.
func (s *Server) listen(ctx context.Context, req *mcp.SubscriptionsListenRequest, next mcp.MethodHandler) (mcp.Result, error) {
	if overStdio(ctx) {
		return next(ctx, "subscriptions/listen", req)
	}
	terminal := func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		return s.route(ctx, method, req, next)
	}
	l := &listener{
		view: func(method string) [sha256.Size]byte {
			list := listRequests[method](req.Session, req.Extra)
			res, err := s.serveChain(untraced(withRequest(ctx, &request{server: s, src: newLiveSource(method, list), rules: newCallerRulesCache()})), method, list, terminal)
			if err != nil {
				return sha256.Sum256([]byte("error: " + err.Error()))
			}
			raw, _ := json.Marshal(struct {
				List      mcp.Result
				Revisions []uint64
			}{res, s.listens.revisionsOf(res)})
			return sha256.Sum256(raw)
		},
		seen: map[string][sha256.Size]byte{},
	}
	key := listenKey{req.Session, RequestID(ctx)}
	s.listens.mu.Lock()
	l.announced = clonedCounts(s.listens.announced)
	s.listens.mu.Unlock()
	for notification, methods := range listChangeMethods {
		if !requested(req.Params.Notifications, notification) {
			continue
		}
		for _, method := range methods {
			l.seen[method] = l.view(method)
		}
	}
	s.listens.mu.Lock()
	if s.listens.open == nil {
		s.listens.open = map[listenKey]*listener{}
	}
	s.listens.open[key] = l
	s.listens.mu.Unlock()
	defer func() {
		s.listens.mu.Lock()
		delete(s.listens.open, key)
		s.listens.mu.Unlock()
	}()
	return next(ctx, "subscriptions/listen", req)
}

// requested reports whether a listen that asked for want hears the
// list-changed notification.
func requested(want *mcp.NotificationSubscriptions, notification string) bool {
	if want == nil {
		return false
	}
	switch notification {
	case "notifications/tools/list_changed":
		return want.ToolsListChanged
	case "notifications/prompts/list_changed":
		return want.PromptsListChanged
	default:
		return want.ResourcesListChanged
	}
}

// clonedCounts returns a copy of counts that is never nil.
func clonedCounts(counts map[string]uint64) map[string]uint64 {
	cloned := make(map[string]uint64, len(counts))
	maps.Copy(cloned, counts)
	return cloned
}

// announcedShift moves the bits of a change set up to the bits that mark
// the same lists as announced by a Notify method. The marks travel with the
// change to the servers this one is mounted on, so their listeners hear of
// it too, as Python FastMCP's notify methods reach the parents' streams.
const announcedShift = 8

// announce publishes the changes in set, marked as announced by a Notify
// method, so every listener hears of them whatever it may see.
func (s *Server) announce(set changeSet) {
	s.changes.publish(set | set<<announcedShift)
}

// countAnnouncements is a change bus listener that counts the changes a
// Notify method announced, on this server or on one mounted on it, which
// screenListChanges sends to every listener. It runs before the
// notification it counts for can be sent.
func (s *Server) countAnnouncements(set changeSet) {
	s.listens.mu.Lock()
	defer s.listens.mu.Unlock()
	if s.listens.announced == nil {
		s.listens.announced = map[string]uint64{}
	}
	for change, notification := range changeNotifications {
		if set&(change<<announcedShift) != 0 {
			s.listens.announced[notification]++
		}
	}
}

// screenListChanges is a sending middleware that drops a list-changed
// notification on a stream whose caller sees the same lists as when it
// last heard of a change, unless a Notify method announced the change
// since. A caller then does not learn that a component it may not see was
// added, removed, or changed. A notification on a stream the server did
// not record, such as one over stdio, is sent.
func (s *Server) screenListChanges(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		methods, ok := listChangeMethods[method]
		if !ok {
			return next(ctx, method, req)
		}
		session, _ := req.GetSession().(*mcp.ServerSession)
		key := listenKey{session, fmt.Sprint(req.GetParams().GetMeta()[mcp.MetaKeySubscriptionID])}
		s.listens.mu.Lock()
		l := s.listens.open[key]
		announced := s.listens.announced[method]
		s.listens.mu.Unlock()
		if l != nil && !l.changed(method, methods, announced) {
			return nil, nil
		}
		return next(ctx, method, req)
	}
}

// changed reports whether the lists in methods differ from what the
// listener last saw, or whether the notification was announced more times
// than the listener has heard, and records what it sees now.
func (l *listener) changed(notification string, methods []string, announced uint64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	changed := announced != l.announced[notification]
	l.announced[notification] = announced
	for _, method := range methods {
		view := l.view(method)
		changed = changed || view != l.seen[method]
		l.seen[method] = view
	}
	return changed
}
