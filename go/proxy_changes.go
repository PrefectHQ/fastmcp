package fastmcp

import "context"

// A shared connection outlives the requests that use it, so it listens
// for the backend's list changes, as Python FastMCP's proxy forwards the
// list-changed notifications that reach its client. A connection made
// for one request ends with it, before a change could arrive, and a list
// request always reads the backend, so a client that lists again sees
// the change.

// recordFront records the server of the request in ctx as one that hears
// of the backend's list changes.
func (p *ProxyProvider) recordFront(ctx context.Context) {
	r, ok := requestFrom(ctx)
	if !ok || r.server == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fronts == nil {
		p.fronts = map[*Server]struct{}{}
	}
	p.fronts[r.server] = struct{}{}
}

// backendChanged drops the cached list that the backend's notification
// with method says changed, so the next lookup reads the backend, and
// tells the clients of every front server.
func (p *ProxyProvider) backendChanged(method string) {
	var announce func(*Server)
	switch method {
	case "notifications/tools/list_changed":
		p.tools.invalidate()
		announce = (*Server).NotifyToolsChanged
	case "notifications/resources/list_changed":
		p.resources.invalidate()
		p.templates.invalidate()
		announce = (*Server).NotifyResourcesChanged
	default:
		p.prompts.invalidate()
		announce = (*Server).NotifyPromptsChanged
	}
	p.mu.Lock()
	fronts := make([]*Server, 0, len(p.fronts))
	for s := range p.fronts {
		fronts = append(fronts, s)
	}
	p.mu.Unlock()
	for _, s := range fronts {
		announce(s)
	}
}
