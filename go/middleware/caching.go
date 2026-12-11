package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/internal/must"
	"github.com/prefectlabs/fastmcp-go/internal/responsecache"
	"github.com/prefectlabs/fastmcp-go/store"
)

const (
	defaultListTTL    = 5 * time.Minute
	defaultContentTTL = time.Hour
	defaultItemSize   = 1 << 20
	defaultMaxEntries = 10_000
)

// CacheSettings configures the caching of one method.
type CacheSettings struct {
	// TTL is how long a response is served from the cache. Zero means
	// the default: 5 minutes for lists, 1 hour for the other methods.
	TTL time.Duration
	// Disabled turns caching off for the method.
	Disabled bool
}

// CallToolCacheSettings configures the caching of tools/call.
type CallToolCacheSettings struct {
	CacheSettings
	// IncludedTools, when not empty, limits caching to the tools it
	// names.
	IncludedTools []string
	// ExcludedTools names tools whose results are never cached.
	ExcludedTools []string
}

// ResponseCachingOptions configures [ResponseCachingMiddleware].
type ResponseCachingOptions struct {
	// Store holds the six methods' cached responses. Nil selects a new
	// in-memory store. Each server uses its own keys in a shared store.
	Store store.Store
	// ListTools, ListResources, and ListPrompts configure the list
	// methods.
	ListTools, ListResources, ListPrompts CacheSettings
	// ReadResource and GetPrompt configure resources/read and
	// prompts/get.
	ReadResource, GetPrompt CacheSettings
	// CallTool configures tools/call.
	CallTool CallToolCacheSettings
	// MaxItemSize limits the JSON bytes per response. A larger response
	// still reaches the caller. Values at or below zero select 1 MiB.
	MaxItemSize int
	// MaxEntries limits the entries this middleware writes across all
	// methods. A new entry evicts the oldest write when the cache is full.
	// Values at or below zero select 10,000. Entries from previous servers
	// expire in the store according to their own TTLs.
	MaxEntries int
	// Partition, when set, returns a name that splits the cache further
	// than the caller does, for a response that depends on more than the
	// caller and the arguments, such as a tenant that a header names.
	Partition func(ctx context.Context) string
	// Live, when set, reports whether a resource must be read each time.
	// The default is true for every skill:// URI, whose files are read
	// from disk.
	Live func(uri string) bool
}

// CacheStatistics counts what the cache did for one method.
type CacheStatistics struct {
	// Hits is how many requests the cache answered, and Misses how many
	// it did not. A store that fails to read counts as a miss.
	Hits, Misses uint64
	// Puts is how many responses it stored.
	Puts uint64
}

// ResponseCachingStatistics holds the statistics of each method.
type ResponseCachingStatistics struct {
	ListTools, ListResources, ListPrompts CacheStatistics
	ReadResource, GetPrompt, CallTool     CacheStatistics
}

// ResponseCachingMiddleware answers repeated requests from a
// [store.Store] for as long as their TTL lasts. It caches tools/call,
// resources/read, prompts/get, tools/list, resources/list, and
// prompts/list, as Python FastMCP's ResponseCachingMiddleware does.
//
// The key includes the server instance, its [fastmcp.ChangeGeneration],
// the caller's token and identity (or transport for a tokenless caller),
// the version selector, and the arguments. Use Partition for responses
// that also depend on a tenant header or other request state.
//
// The middleware bypasses servers with mounted children, servers whose
// SDK registry was exposed through [fastmcp.Server.MCP], and requests with
// active caller visibility rules. It skips storage when the request ran
// an auth check, consulted a proxy backend, read a live resource, or received
// only part of a provider list. This includes work performed by nested calls.
//
// Errors, requests for client input and their continuations, and task
// results also bypass storage. A failed store read falls through to the
// handler. A failed write leaves the handler's response intact. A hit is
// a copy decoded from JSON.
//
// Add it after the middleware whose results it should keep: a
// middleware added after it, such as [ToolInjectionMiddleware], runs
// only on a miss.
type ResponseCachingMiddleware struct {
	fastmcp.BaseMiddleware
	store     store.Store
	index     *entryIndex
	maxItem   int
	partition func(context.Context) string
	live      func(string) bool
	call      CallToolCacheSettings

	listTools, listResources, listPrompts *cacheArea
	readResource, getPrompt, callTool     *cacheArea
}

// cacheArea is the cache of one method: a collection of the store, a TTL,
// and counters.
type cacheArea struct {
	collection, resultField string
	ttl                     time.Duration
	disabled                bool
	hits, misses            atomic.Uint64
	puts                    atomic.Uint64
}

func (a *cacheArea) statistics() CacheStatistics {
	return CacheStatistics{Hits: a.hits.Load(), Misses: a.misses.Load(), Puts: a.puts.Load()}
}

func newCacheArea(collection, resultField string, s CacheSettings, defaultTTL time.Duration) *cacheArea {
	if s.TTL < 0 {
		panic("middleware: NewResponseCachingMiddleware: a TTL must not be negative")
	}
	if s.TTL == 0 {
		s.TTL = defaultTTL
	}
	return &cacheArea{collection: collection, resultField: resultField, ttl: s.TTL, disabled: s.Disabled}
}

// NewResponseCachingMiddleware returns a [ResponseCachingMiddleware]
// configured by opts. It panics when a TTL is negative.
func NewResponseCachingMiddleware(opts ResponseCachingOptions) *ResponseCachingMiddleware {
	st := opts.Store
	if st == nil {
		st = store.NewMemory()
	}
	maxItem, maxEntries := limitOrDefault(opts.MaxItemSize, defaultItemSize), limitOrDefault(opts.MaxEntries, defaultMaxEntries)
	live := opts.Live
	if live == nil {
		live = func(uri string) bool { return strings.HasPrefix(uri, "skill://") }
	}
	return &ResponseCachingMiddleware{
		store:         st,
		index:         newEntryIndex(maxEntries),
		maxItem:       maxItem,
		partition:     opts.Partition,
		live:          live,
		call:          opts.CallTool,
		listTools:     newCacheArea("tools/list", "tools", opts.ListTools, defaultListTTL),
		listResources: newCacheArea("resources/list", "resources", opts.ListResources, defaultListTTL),
		listPrompts:   newCacheArea("prompts/list", "prompts", opts.ListPrompts, defaultListTTL),
		readResource:  newCacheArea("resources/read", "contents", opts.ReadResource, defaultContentTTL),
		getPrompt:     newCacheArea("prompts/get", "messages", opts.GetPrompt, defaultContentTTL),
		callTool:      newCacheArea("tools/call", "content", opts.CallTool.CacheSettings, defaultContentTTL),
	}
}

// limitOrDefault uses the configured limit when it is positive.
func limitOrDefault(n, def int) int {
	if n <= 0 {
		return def
	}
	return n
}

// Statistics returns what the cache has done since it was built.
func (m *ResponseCachingMiddleware) Statistics() ResponseCachingStatistics {
	return ResponseCachingStatistics{
		ListTools: m.listTools.statistics(), ListResources: m.listResources.statistics(),
		ListPrompts: m.listPrompts.statistics(), ReadResource: m.readResource.statistics(),
		GetPrompt: m.getPrompt.statistics(), CallTool: m.callTool.statistics(),
	}
}

// OnListTools serves the caller's cached tool list, or lists and keeps it.
func (m *ResponseCachingMiddleware) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	return through(ctx, m, m.listTools, m.requestKey(ctx, nil), func() (*mcp.ListToolsResult, error) { return next(ctx, req) }, always)
}

// OnListResources serves the caller's cached resource list, or lists and
// keeps it.
func (m *ResponseCachingMiddleware) OnListResources(ctx context.Context, req *mcp.ListResourcesRequest, next fastmcp.CallNext[*mcp.ListResourcesRequest, *mcp.ListResourcesResult]) (*mcp.ListResourcesResult, error) {
	return through(ctx, m, m.listResources, m.requestKey(ctx, nil), func() (*mcp.ListResourcesResult, error) { return next(ctx, req) }, always)
}

// OnListPrompts serves the caller's cached prompt list, or lists and
// keeps it.
func (m *ResponseCachingMiddleware) OnListPrompts(ctx context.Context, req *mcp.ListPromptsRequest, next fastmcp.CallNext[*mcp.ListPromptsRequest, *mcp.ListPromptsResult]) (*mcp.ListPromptsResult, error) {
	return through(ctx, m, m.listPrompts, m.requestKey(ctx, nil), func() (*mcp.ListPromptsResult, error) { return next(ctx, req) }, always)
}

// OnCallTool serves a cached result for the same tool, version, and
// arguments, or calls the tool and keeps a result that finished without
// an error.
func (m *ResponseCachingMiddleware) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	args, ok := canonicalArguments(req.Params.Arguments)
	if m.callTool.disabled || responsecache.Bypassed(ctx) || !m.callsTool(req.Params.Name) || !ok || req.Params.RequestState != "" || req.Params.InputResponses != nil {
		return next(ctx, req)
	}
	key := m.requestKey(ctx, req.Params.Meta, req.Params.Name, args)
	if key == "" {
		return next(ctx, req)
	}
	if hit := new(mcp.CallToolResult); m.get(ctx, m.callTool, key, hit) {
		// The call skips the checks the server makes before a tool
		// runs, so the headers are checked here, as they would be.
		if err := fastmcp.CheckToolCallHeaders(ctx); err != nil {
			return nil, err
		}
		return hit, nil
	}
	res, err := next(ctx, req)
	if result, isResult := res.(*mcp.CallToolResult); err == nil && !responsecache.Bypassed(ctx) && isResult && result != nil && !result.IsError && !asksForInput(result.NeedsInput(), len(result.InputRequests), result.RequestState) {
		m.put(ctx, m.callTool, key, result)
	}
	return res, err
}

// OnReadResource serves a cached read of the same URI and version, or
// reads and keeps it. A resource that Live names is always read.
func (m *ResponseCachingMiddleware) OnReadResource(ctx context.Context, req *mcp.ReadResourceRequest, next fastmcp.CallNext[*mcp.ReadResourceRequest, *mcp.ReadResourceResult]) (*mcp.ReadResourceResult, error) {
	if m.readResource.disabled || req.Params.RequestState != "" || req.Params.InputResponses != nil || m.live(req.Params.URI) {
		responsecache.PreventStorage(ctx)
		return next(ctx, req)
	}
	return through(ctx, m, m.readResource, m.requestKey(ctx, req.Params.Meta, req.Params.URI), func() (*mcp.ReadResourceResult, error) { return next(ctx, req) },
		func(r *mcp.ReadResourceResult) bool {
			return !asksForInput(r.NeedsInput(), len(r.InputRequests), r.RequestState)
		})
}

// OnGetPrompt serves a cached prompt for the same name, version, and
// arguments, or renders and keeps it.
func (m *ResponseCachingMiddleware) OnGetPrompt(ctx context.Context, req *mcp.GetPromptRequest, next fastmcp.CallNext[*mcp.GetPromptRequest, *mcp.GetPromptResult]) (*mcp.GetPromptResult, error) {
	if m.getPrompt.disabled || req.Params.RequestState != "" || req.Params.InputResponses != nil {
		return next(ctx, req)
	}
	args := canonicalJSON(req.Params.Arguments)
	return through(ctx, m, m.getPrompt, m.requestKey(ctx, req.Params.Meta, req.Params.Name, args), func() (*mcp.GetPromptResult, error) { return next(ctx, req) },
		func(r *mcp.GetPromptResult) bool {
			return !asksForInput(r.NeedsInput(), len(r.InputRequests), r.RequestState)
		})
}

// asksForInput reports whether a result is a request for client input,
// which belongs to one round of one flow and is never a stable answer.
func asksForInput(needsInput bool, requests int, state string) bool {
	return needsInput || requests > 0 || state != ""
}

func always[R any](*R) bool { return true }

// callsTool reports whether the settings allow caching a tool's results.
func (m *ResponseCachingMiddleware) callsTool(name string) bool {
	if len(m.call.IncludedTools) > 0 && !slices.Contains(m.call.IncludedTools, name) {
		return false
	}
	return !slices.Contains(m.call.ExcludedTools, name)
}

// through returns the cached response under key, or the response that
// next returns, which it keeps when storable allows. An error is never
// kept.
func through[R any](ctx context.Context, m *ResponseCachingMiddleware, a *cacheArea, key string, next func() (*R, error), storable func(*R) bool) (*R, error) {
	if a.disabled || key == "" || responsecache.Bypassed(ctx) {
		return next()
	}
	if hit := new(R); m.get(ctx, a, key, hit) {
		return hit, nil
	}
	res, err := next()
	if err == nil && res != nil && storable(res) && !responsecache.Bypassed(ctx) {
		m.put(ctx, a, key, res)
	}
	return res, err
}

// get decodes the entry under key into into, and reports whether there
// was a usable one. A store that fails, or an entry that does not decode,
// is a miss, never a response.
func (m *ResponseCachingMiddleware) get(ctx context.Context, a *cacheArea, key string, into any) bool {
	raw, found, err := m.store.Get(ctx, a.collection, key)
	if err == nil && found {
		if err = a.decode(key, raw, into); err == nil {
			a.hits.Add(1)
			return true
		}
	}
	if err != nil {
		fastmcp.Logger(ctx).Warn("fastmcp: the response cache could not read an entry; answering without it", "collection", a.collection, "error", err)
	}
	a.misses.Add(1)
	return false
}

// storedResponse binds a payload to its method and request. SDK result types
// ignore unknown JSON fields, so decoding the payload alone cannot establish
// which method produced it.
type storedResponse struct {
	Method string          `json:"method"`
	Key    string          `json:"key"`
	Result json.RawMessage `json:"result"`
}

var errInvalidCacheEntry = errors.New("response cache entry does not match the request or result type")

func (a *cacheArea) decode(key string, raw json.RawMessage, into any) error {
	var record storedResponse
	if err := json.Unmarshal(raw, &record); err != nil {
		return err
	}
	if record.Method != a.collection || record.Key != key {
		return errInvalidCacheEntry
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(record.Result, &fields) != nil || fields[a.resultField] == nil {
		return errInvalidCacheEntry
	}
	return json.Unmarshal(record.Result, into)
}

// put stores value for the area's TTL if it fits both limits. A failed
// eviction or write leaves the handler's response available to the caller.
func (m *ResponseCachingMiddleware) put(ctx context.Context, a *cacheArea, key string, value any) {
	data, err := json.Marshal(value)
	if err != nil || len(data) > m.maxItem {
		return
	}
	record := must.Value(json.Marshal(storedResponse{Method: a.collection, Key: key, Result: data}))
	if err := m.index.put(ctx, m.store, indexedKey{a.collection, key}, record, a.ttl); err != nil {
		fastmcp.Logger(ctx).Warn("fastmcp: the response cache could not write an entry", "collection", a.collection, "error", err)
		return
	}
	a.puts.Add(1)
}
