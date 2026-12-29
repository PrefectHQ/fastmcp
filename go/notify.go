package fastmcp

import (
	"context"
	"fmt"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// RemoveTool stops serving the tool registered under name with [AddTool],
// every version of it when it has versions (see [Versioned]), and reports
// whether there was one. A client that listens for list
// changes hears of it. Only a tool added through this package is removed;
// one added through [Server.MCP] is removed with the SDK's RemoveTools.
func (s *Server) RemoveTool(name string) bool {
	if s.versioned.remove("tool", name, "") {
		s.unlinkApp(name)
		return true
	}
	if !s.isRegistered("tool", name) {
		return false
	}
	s.unlinkApp(name)
	s.mcp.RemoveTools(name)
	s.unbindTool(name)
	s.forget("tool", name)
	s.changed("tool")
	return true
}

// RemovePrompt stops serving the prompt registered under name with
// [AddPrompt], and reports whether there was one. See [Server.RemoveTool].
func (s *Server) RemovePrompt(name string) bool {
	if s.versioned.remove("prompt", name, "") {
		s.forgetCompleters("prompt", name)
		return true
	}
	if !s.isRegistered("prompt", name) {
		return false
	}
	s.forgetCompleters("prompt", name)
	s.mcp.RemovePrompts(name)
	s.forget("prompt", name)
	s.changed("prompt")
	return true
}

// RemoveResource stops serving the fixed resource registered at uri with
// [AddResource], and reports whether there was one. See [Server.RemoveTool].
//
// A resource that belongs to a skill is not removed, and RemoveResource
// reports false: the skill's files, its manifest, and skills/list stay
// consistent, because a skill is added and replaced as a whole.
func (s *Server) RemoveResource(uri string) bool {
	if s.ownedBySkill(uri) {
		return false
	}
	if s.versioned.remove("resource", uri, "") {
		return true
	}
	if !s.isRegistered("resource", uri) {
		return false
	}
	s.mcp.RemoveResources(uri)
	s.forget("resource", uri)
	s.changed("resource")
	return true
}

// RemoveResourceTemplate stops serving the template registered with
// [AddResourceTemplate] under uriTemplate, written as it was there, and
// reports whether there was one. See [Server.RemoveTool].
func (s *Server) RemoveResourceTemplate(uriTemplate string) bool {
	if s.versioned.remove("resource template", uriTemplate, "") {
		s.forgetCompleters("resource template", uriTemplate)
		return true
	}
	if !s.isRegistered("resource template", uriTemplate) {
		return false
	}
	// The template parsed when it was added, so it parses again.
	tmpl, _ := parseTemplate(uriTemplate)
	s.mu.Lock()
	s.routes = slices.DeleteFunc(s.routes, func(r *templateRoute) bool { return r.authored == uriTemplate })
	delete(s.advertised, tmpl.sdkForm)
	s.mu.Unlock()
	s.forgetCompleters("resource template", uriTemplate)
	s.mcp.RemoveResourceTemplates(tmpl.sdkForm)
	s.forget("resource template", uriTemplate)
	s.changed("resource template")
	return true
}

// ownedBySkill reports whether uri is a resource that AddSkill registered.
func (s *Server) ownedBySkill(uri string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, skill := range s.skills {
		if slices.Contains(resourceURIs(skill), uri) {
			return true
		}
	}
	return false
}

// isRegistered reports whether a component was registered under kind and
// key through this package.
func (s *Server) isRegistered(kind, key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.registered[componentKey{kind, key}]
}

// forget drops the record of a component registered through this
// package, and its checks. The Remove methods call it only once the SDK
// and the routes no longer serve the component: until then the checks
// keep hiding it from the callers they deny.
func (s *Server) forget(kind, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := componentKey{kind, key}
	delete(s.registered, k)
	delete(s.componentAuth, k)
	if kind == "tool" {
		delete(s.falseHints, key)
	}
}

// NotifyToolsChanged tells every client listening for tool list changes
// that the list changed. The server does this itself when a tool is added
// or removed and when a provider is added; call it when a provider's
// tools change on their own. Python FastMCP's notify_tools_changed.
//
// When the server notifies of an added or removed component itself, a
// client hears of it only when the tool list it may see changed, as
// [Authorize] and [AuthMiddleware] decide. NotifyToolsChanged reaches
// every listening client, as in Python, including one that may see none
// of the change.
//
// The SDK sends the notification 10 milliseconds after the last change, so
// calls that keep coming faster than that postpone it until they stop.
// Adding or removing the same component from two goroutines at once is not
// supported: the server's record of it and the SDK's registry can end up
// disagreeing.
func (s *Server) NotifyToolsChanged() { s.announce(toolsChanged) }

// NotifyPromptsChanged tells every client listening for prompt list
// changes that the list changed. See [Server.NotifyToolsChanged].
func (s *Server) NotifyPromptsChanged() { s.announce(promptsChanged) }

// NotifyResourcesChanged tells every client listening for resource list
// changes that the list of resources or templates changed. See
// [Server.NotifyToolsChanged].
func (s *Server) NotifyResourcesChanged() { s.announce(resourcesChanged) }

// NotifyResourceUpdated tells the clients subscribed to uri that the
// resource changed, so they can read it again. A client subscribes by
// naming the URI in subscriptions/listen, which the SDK client's Subscribe
// does. The URI is matched exactly, so pass it as clients see it. A client
// that may not read the resource, because of [Authorize] or
// [AuthMiddleware] checks, is not told. It returns no error when nobody is
// subscribed. Python FastMCP's notify_resource_updated.
func (s *Server) NotifyResourceUpdated(ctx context.Context, uri string) error {
	s.changes.publish(0)
	return s.notifySubscribers(ctx, uri)
}

// notifyListeners makes the SDK send list-changed notifications for the
// lists in set, through the subscriptions/listen streams it already
// serves. The SDK has no call that only notifies, but it notifies, after a
// debounce, whenever a component is added or removed. Adding and removing
// a placeholder triggers that without changing what any list shows,
// because the lists drop it and every other path answers it as unknown.
// The lock only keeps two notifiers from interleaving their add and
// remove. A request that arrives between them does not see the
// placeholder, because the lists drop it and the sentinel handlers answer
// a call, read, or get as unknown.
func (s *Server) notifyListeners(set changeSet) {
	if set == 0 {
		return
	}
	s.sentinelMu.Lock()
	defer s.sentinelMu.Unlock()
	if set&toolsChanged != 0 {
		s.mcp.AddTool(&mcp.Tool{Name: listChangedSentinel, InputSchema: map[string]any{"type": "object"}}, sentinelTool)
		s.mcp.RemoveTools(listChangedSentinel)
	}
	if set&promptsChanged != 0 {
		s.mcp.AddPrompt(&mcp.Prompt{Name: listChangedSentinel}, sentinelPrompt)
		s.mcp.RemovePrompts(listChangedSentinel)
	}
	if set&resourcesChanged != 0 {
		s.mcp.AddResource(&mcp.Resource{URI: listChangedSentinel, Name: listChangedSentinel}, sentinelResource)
		s.mcp.RemoveResources(listChangedSentinel)
	}
}

func sentinelTool(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf("unknown tool %q", req.Params.Name)}
}

func sentinelPrompt(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
	return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf("unknown prompt %q", req.Params.Name)}
}

func sentinelResource(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	return nil, mcp.ResourceNotFoundError(req.Params.URI)
}
