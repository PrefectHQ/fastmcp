package middleware_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/middleware"
	"github.com/prefectlabs/fastmcp-go/store"
	"github.com/prefectlabs/fastmcp-go/transform"
)

// cachedFixture is a server behind a response cache whose handlers count
// how often they run.
type cachedFixture struct {
	server *fastmcp.Server
	cache  *middleware.ResponseCachingMiddleware
	runs   atomic.Int64
	client *client.Client
}

type countIn struct {
	N int `json:"n"`
}

// newCachedFixture returns a fixture with a tool, a failing tool, a
// resource, a skill-like resource, and a prompt behind a cache that opts
// configure, and a connected client.
func newCachedFixture(t *testing.T, opts middleware.ResponseCachingOptions) *cachedFixture {
	t.Helper()
	f := &cachedFixture{cache: middleware.NewResponseCachingMiddleware(opts)}
	f.server = fastmcp.New("cached",
		fastmcp.WithLogger(slog.New(slog.DiscardHandler)),
		fastmcp.WithMiddleware(f.cache),
	)
	fastmcp.AddTool(f.server, "count", func(_ context.Context, in countIn) (string, error) {
		return fmt.Sprintf("run %d for %d", f.runs.Add(1), in.N), nil
	})
	fastmcp.AddTool(f.server, "boom", func(context.Context, struct{}) (string, error) {
		f.runs.Add(1)
		return "", errors.New("upstream is down")
	})
	fastmcp.AddResource(f.server, "data://count", func(context.Context) (string, error) {
		return fmt.Sprintf("run %d", f.runs.Add(1)), nil
	})
	fastmcp.AddResource(f.server, "skill://demo/SKILL.md", func(context.Context) (string, error) {
		return fmt.Sprintf("run %d", f.runs.Add(1)), nil
	})
	fastmcp.AddPrompt(f.server, "greet", func(_ context.Context, in struct {
		Who string `json:"who"`
	},
	) (string, error) {
		return fmt.Sprintf("run %d for %s", f.runs.Add(1), in.Who), nil
	})
	f.client = fastmcptest.Connect(t, f.server)
	return f
}

func (f *cachedFixture) callCount(t *testing.T, n int) string {
	t.Helper()
	res, err := f.client.CallTool(t.Context(), "count", map[string]any{"n": n})
	if err != nil {
		t.Fatal(err)
	}
	return firstText(res)
}

func TestCachedToolCallsRunOncePerArguments(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	got := []string{f.callCount(t, 1), f.callCount(t, 1), f.callCount(t, 2)}
	want := []string{"run 1 for 1", "run 1 for 1", "run 2 for 2"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if s := f.cache.Statistics().CallTool; s.Hits != 1 || s.Misses != 2 || s.Puts != 2 {
		t.Fatalf("statistics %+v", s)
	}
}

func TestCachedToolCallsIgnoreTheOrderOfArgumentKeys(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	fastmcp.AddTool(f.server, "pair", func(_ context.Context, _ struct {
		A int `json:"a"`
		B int `json:"b"`
	},
	) (string, error) {
		return strconv.FormatInt(f.runs.Add(1), 10), nil
	})
	first, _ := f.client.CallTool(t.Context(), "pair", map[string]any{"a": 1, "b": 2})
	second, _ := f.client.CallTool(t.Context(), "pair", map[string]any{"b": 2, "a": 1})
	if firstText(first) != firstText(second) {
		t.Fatalf("%q then %q", firstText(first), firstText(second))
	}
}

func TestErrorsAreNeverCached(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	for _, name := range []string{"boom", "boom", "missing", "missing"} {
		_, _ = f.client.CallTool(t.Context(), name, nil)
	}
	if got := f.runs.Load(); got != 2 {
		t.Fatalf("boom ran %d times, want 2", got)
	}
	if s := f.cache.Statistics().CallTool; s.Puts != 0 {
		t.Fatalf("statistics %+v", s)
	}
}

func TestToolSettingsChooseWhichToolsAreCached(t *testing.T) {
	t.Parallel()
	cases := map[string]middleware.CallToolCacheSettings{
		"excluded":     {ExcludedTools: []string{"count"}},
		"not included": {IncludedTools: []string{"other"}},
		"disabled":     {CacheSettings: middleware.CacheSettings{Disabled: true}},
	}
	for name, settings := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCachedFixture(t, middleware.ResponseCachingOptions{CallTool: settings})
			if first, second := f.callCount(t, 1), f.callCount(t, 1); first == second {
				t.Fatalf("both calls answered %q", first)
			}
		})
	}
}

func TestIncludedToolsAreCached(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{CallTool: middleware.CallToolCacheSettings{IncludedTools: []string{"count"}}})
	if first, second := f.callCount(t, 1), f.callCount(t, 1); first != second {
		t.Fatalf("%q then %q", first, second)
	}
}

func TestCachedResourcesAndPromptsRunOnce(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	ctx := t.Context()
	for range 2 {
		if _, err := f.client.ReadResource(ctx, "data://count"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.client.GetPrompt(ctx, "greet", map[string]string{"who": "ann"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.client.GetPrompt(ctx, "greet", map[string]string{"who": "bob"}); err != nil {
		t.Fatal(err)
	}
	if got := f.runs.Load(); got != 3 {
		t.Fatalf("handlers ran %d times, want 3", got)
	}
}

func TestSkillResourcesAreAlwaysRead(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	for range 2 {
		if _, err := f.client.ReadResource(t.Context(), "skill://demo/SKILL.md"); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.runs.Load(); got != 2 {
		t.Fatalf("handler ran %d times, want 2", got)
	}
}

func TestLiveChoosesTheResourcesThatAreAlwaysRead(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{Live: func(uri string) bool { return uri == "data://count" }})
	for range 2 {
		if _, err := f.client.ReadResource(t.Context(), "data://count"); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.runs.Load(); got != 2 {
		t.Fatalf("handler ran %d times, want 2", got)
	}
}

func TestCachedListsIncludeAnEmptyOne(t *testing.T) {
	t.Parallel()
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})
	s := fastmcp.New("empty", fastmcp.WithMiddleware(cache))
	c := fastmcptest.Connect(t, s)
	for range 2 {
		if _, err := c.ListPrompts(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := c.ListResources(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := c.ListTools(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	stats := cache.Statistics()
	if stats.ListPrompts.Hits != 1 || stats.ListResources.Hits != 1 || stats.ListTools.Hits != 1 {
		t.Fatalf("statistics %+v", stats)
	}
}

func TestListSettingsTurnCachingOff(t *testing.T) {
	t.Parallel()
	off := middleware.CacheSettings{Disabled: true}
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{
		ListTools: off, ListResources: off, ListPrompts: off, ReadResource: off, GetPrompt: off,
	})
	s := fastmcp.New("off", fastmcp.WithMiddleware(cache))
	fastmcp.AddResource(s, "data://x", func(context.Context) (string, error) { return "x", nil })
	fastmcp.AddPrompt(s, "p", func(context.Context, struct{}) (string, error) { return "p", nil })
	c := fastmcptest.Connect(t, s)
	for range 2 {
		_, _ = c.ListTools(t.Context())
		_, _ = c.ListResources(t.Context())
		_, _ = c.ListPrompts(t.Context())
		_, _ = c.ReadResource(t.Context(), "data://x")
		_, _ = c.GetPrompt(t.Context(), "p", nil)
	}
	if stats := cache.Statistics(); stats != (middleware.ResponseCachingStatistics{}) {
		t.Fatalf("statistics %+v", stats)
	}
}

// changes lists what makes the next identical request miss.
var changes = map[string]func(f *cachedFixture){
	"server disable": func(f *cachedFixture) { f.server.Disable(fastmcp.Match{Names: []string{"other"}}) },
	"component add": func(f *cachedFixture) {
		fastmcp.AddTool(f.server, "later", func(context.Context, struct{}) (string, error) { return "", nil })
	},
	"component remove": func(f *cachedFixture) { f.server.RemoveTool("boom") },
	"version filter":   func(f *cachedFixture) { f.server.AddVersionFilter(fastmcp.VersionFilter{GTE: "1"}) },
}

func TestAChangeToWhatCallersSeeMakesTheNextRequestAMiss(t *testing.T) {
	t.Parallel()
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCachedFixture(t, middleware.ResponseCachingOptions{})
			ctx := t.Context()
			_, _ = f.client.ListTools(ctx)
			f.callCount(t, 1)
			change(f)
			_, _ = f.client.ListTools(ctx)
			f.callCount(t, 1)
			stats := f.cache.Statistics()
			if stats.ListTools.Hits != 0 || stats.CallTool.Hits != 0 {
				t.Fatalf("statistics %+v", stats)
			}
		})
	}
}

func TestADisabledToolIsNotServedFromTheCache(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	f.callCount(t, 1)
	f.server.Disable(fastmcp.Match{Names: []string{"count"}})
	if _, err := f.client.CallTool(t.Context(), "count", map[string]any{"n": 1}); err == nil {
		t.Fatal("a disabled tool answered from the cache")
	}
}

func TestACallersOwnRulesMakeTheirNextRequestAMiss(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	fastmcp.AddTool(f.server, "hide", func(ctx context.Context, _ struct{}) (string, error) {
		return "hidden", fastmcp.DisableComponents(ctx, fastmcp.Match{Names: []string{"count"}})
	})
	f.callCount(t, 1)
	if _, err := f.client.CallTool(t.Context(), "hide", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.CallTool(t.Context(), "count", map[string]any{"n": 1}); err == nil {
		t.Fatal("a tool the caller disabled answered from the cache")
	}
}

func TestAMountedServersChangeMakesTheNextRequestAMiss(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	child := fastmcp.New("child")
	f.server.Mount(child)
	_, _ = f.client.ListTools(t.Context())
	fastmcp.AddTool(child, "later", func(context.Context, struct{}) (string, error) { return "", nil })
	tools, err := f.client.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fmt.Sprint(toolNames(tools)), "later") {
		t.Fatalf("tools %v", toolNames(tools))
	}
}

// authedFixture serves a cached tool that answers with the client ID of
// the caller, to two tokens.
func authedFixture(t *testing.T) (ann, bob *client.Client, runs *atomic.Int64) {
	t.Helper()
	runs = &atomic.Int64{}
	s := fastmcp.New("authed",
		fastmcp.WithLogger(slog.New(slog.DiscardHandler)),
		fastmcp.WithMiddleware(middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})),
		fastmcp.WithAuth(&auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
			"ann": {ClientID: "ann", Scopes: []string{"admin"}},
			"bob": {ClientID: "bob"},
		}}),
	)
	fastmcp.AddTool(s, "whoami", func(ctx context.Context, _ struct{}) (string, error) {
		runs.Add(1)
		token, _ := fastmcp.AccessToken(ctx)
		return token.ClientID, nil
	})
	fastmcp.AddTool(s, "admin", func(context.Context, struct{}) (string, error) { return "secret", nil },
		fastmcp.Authorize(fastmcp.RequireScopes("admin")))
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)
	connect := func(token string) *client.Client {
		c, err := client.Connect(t.Context(), client.HTTP(web.URL, client.WithHTTPClient(web.Client()), client.WithBearerToken(token)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	return connect("ann"), connect("bob"), runs
}

func TestOneCallersResponsesAreNeverServedToAnother(t *testing.T) {
	t.Parallel()
	ann, bob, runs := authedFixture(t)
	ctx := t.Context()
	var answers []string
	for _, c := range []*client.Client{ann, bob, ann, bob} {
		res, err := c.CallTool(ctx, "whoami", nil)
		if err != nil {
			t.Fatal(err)
		}
		answers = append(answers, firstText(res))
	}
	if fmt.Sprint(answers) != "[ann bob ann bob]" || runs.Load() != 2 {
		t.Fatalf("answers %v after %d runs", answers, runs.Load())
	}
}

func TestOneCallersListIsNeverServedToAnother(t *testing.T) {
	t.Parallel()
	ann, bob, _ := authedFixture(t)
	var seen []string
	for _, c := range []*client.Client{ann, bob, ann, bob} {
		tools, err := c.ListTools(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, fmt.Sprint(toolNames(tools)))
	}
	if want := "[[admin whoami] [whoami] [admin whoami] [whoami]]"; fmt.Sprint(seen) != want {
		t.Fatalf("lists %v, want %v", seen, want)
	}
}

func TestACallerWithoutScopeIsRefusedAfterAnotherWasServed(t *testing.T) {
	t.Parallel()
	ann, bob, _ := authedFixture(t)
	if _, err := ann.CallTool(t.Context(), "admin", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := bob.CallTool(t.Context(), "admin", nil); err == nil {
		t.Fatal("a caller without the scope was served another's result")
	}
}

func TestPartitionSplitsTheCacheFurther(t *testing.T) {
	t.Parallel()
	var tenant atomic.Pointer[string]
	tenant.Store(new("a"))
	f := newCachedFixture(t, middleware.ResponseCachingOptions{Partition: func(context.Context) string { return *tenant.Load() }})
	first := f.callCount(t, 1)
	tenant.Store(new("b"))
	second := f.callCount(t, 1)
	if first == second {
		t.Fatalf("both tenants got %q", first)
	}
}

func TestResponsesOverTheItemSizeAreNotStored(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{MaxItemSize: 10})
	if first, second := f.callCount(t, 1), f.callCount(t, 1); first == second {
		t.Fatalf("both calls answered %q", first)
	}
}

func TestTheOldestEntriesLeaveWhenThereAreTooMany(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{MaxEntries: 2})
	for _, n := range []int{1, 2, 3} {
		f.callCount(t, n)
	}
	if got := f.callCount(t, 3); got != "run 3 for 3" {
		t.Fatalf("the newest entry was lost: %q", got)
	}
	if got := f.callCount(t, 1); got != "run 4 for 1" {
		t.Fatalf("the oldest entry stayed: %q", got)
	}
}

// brokenStore fails the operations that failing names.
type brokenStore struct {
	store.Store
	failGet, failPut bool
	corrupt          string
	replaceResult    json.RawMessage
}

func (b *brokenStore) Get(ctx context.Context, collection, key string) (json.RawMessage, bool, error) {
	if b.failGet {
		return nil, false, errors.New("store is down")
	}
	raw, ok, err := b.Store.Get(ctx, collection, key)
	if b.replaceResult != nil && ok {
		var rec map[string]json.RawMessage
		if decodeErr := json.Unmarshal(raw, &rec); decodeErr != nil {
			return nil, false, decodeErr
		}
		rec["result"] = b.replaceResult
		changed, encodeErr := json.Marshal(rec)
		return changed, true, encodeErr
	}
	if b.corrupt != "" && ok {
		return []byte(b.corrupt), true, err
	}
	return raw, ok, err
}

func (b *brokenStore) Put(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) error {
	if b.failPut {
		return errors.New("store is down")
	}
	return b.Store.Put(ctx, collection, key, value, ttl)
}

func TestAStoreThatFailsMakesEveryRequestAMiss(t *testing.T) {
	t.Parallel()
	cases := map[string]*brokenStore{
		"read fails":                      {failGet: true},
		"write fails":                     {failPut: true},
		"entry does not decode":           {corrupt: `{"content": 7}`},
		"invalid JSON":                    {corrupt: "{"},
		"null entry":                      {corrupt: " null "},
		"entry from another method":       {corrupt: `{"tools":[]}`},
		"wrong result in a tool entry":    {replaceResult: json.RawMessage(`{"tools":[]}`)},
		"invalid content in a tool entry": {replaceResult: json.RawMessage(`{"content":7}`)},
	}
	for name, broken := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			broken.Store = store.NewMemory()
			f := newCachedFixture(t, middleware.ResponseCachingOptions{Store: broken})
			if first, second := f.callCount(t, 1), f.callCount(t, 1); second != "run 2 for 1" {
				t.Fatalf("first call answered %q, second answered %q", first, second)
			}
		})
	}
}

func TestInputRoundsAreNeverCached(t *testing.T) {
	t.Parallel()
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})
	s := fastmcp.New("asks", fastmcp.WithLogger(slog.New(slog.DiscardHandler)), fastmcp.WithMiddleware(cache))
	var runs atomic.Int64
	fastmcp.AddTool(s, "ask", func(ctx context.Context, _ struct{}) (string, error) {
		runs.Add(1)
		answer, err := fastmcp.ElicitValue[string](ctx, "name", "name?")
		return answer.Value, err
	})
	c := fastmcptest.Connect(t, s, client.WithElicitationHandler(func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"value": "ann"}}, nil
	}))
	for range 2 {
		if _, err := c.CallTool(t.Context(), "ask", nil); err != nil {
			t.Fatal(err)
		}
	}
	if stats := cache.Statistics().CallTool; stats.Hits != 0 || stats.Puts != 0 || runs.Load() != 4 {
		t.Fatalf("statistics %+v after %d runs", stats, runs.Load())
	}
}

func TestNegativeTTLPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("no panic")
		}
	}()
	middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{ListTools: middleware.CacheSettings{TTL: -time.Second}})
}

type regionArgs struct {
	Region string `json:"region" mcpheader:"Region"`
}

// postDeploy posts a tools/call for deploy over HTTP with the given
// Mcp-Param-Region header and returns the status.
func postDeploy(t *testing.T, url, region string) int {
	t.Helper()
	body := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"t","version":"0"},"io.modelcontextprotocol/clientCapabilities":{}},"name":"deploy","arguments":{"region":"us-west1"}}}`)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, body)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"Content-Type": "application/json", "Accept": "application/json, text/event-stream",
		"Mcp-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call", "Mcp-Name": "deploy", "Mcp-Param-Region": region,
	} {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode
}

func TestACachedToolCallStillChecksItsParamHeaders(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("web", fastmcp.WithLogger(slog.New(slog.DiscardHandler)),
		fastmcp.WithStateKey([]byte(strings.Repeat("k", 32))),
		fastmcp.WithMiddleware(middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})))
	fastmcp.AddTool(s, "deploy", func(context.Context, regionArgs) (string, error) { return "ok", nil })
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)
	got := []int{postDeploy(t, web.URL, "us-west1"), postDeploy(t, web.URL, "us-west1"), postDeploy(t, web.URL, "eu-west1")}
	if fmt.Sprint(got) != "[200 200 400]" {
		t.Fatalf("statuses %v", got)
	}
}

func TestEachRequestedVersionHasItsOwnEntry(t *testing.T) {
	t.Parallel()
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})
	runs := 0
	next := func(context.Context, *mcp.CallToolRequest) (mcp.Result, error) {
		runs++
		return &mcp.CallToolResult{}, nil
	}
	for _, version := range []string{"1", "2", "1", "2"} {
		req := echoRequest()
		req.Params.Meta = mcp.Meta{"fastmcp": map[string]any{"version": version}}
		if _, err := cache.OnCallTool(t.Context(), req, next); err != nil {
			t.Fatal(err)
		}
	}
	if runs != 2 {
		t.Fatalf("the tool ran %d times, want 2", runs)
	}
}

func TestAListServedThroughARenameMissesAfterAVisibilityChangeByTheNewName(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	f.server.AddTransform(transform.Tools(map[string]transform.ToolConfig{"count": {Name: "total"}}))
	before, err := f.client.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.client.ListTools(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.server.Disable(fastmcp.Match{Names: []string{"total"}})
	after, err := f.client.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(toolNames(before), "total") || slices.Contains(toolNames(after), "total") || f.cache.Statistics().ListTools.Hits != 1 {
		t.Fatalf("before %v, after %v, statistics %+v", toolNames(before), toolNames(after), f.cache.Statistics().ListTools)
	}
}

func TestAddingATransformMakesTheNextRequestAMiss(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	f.callCount(t, 1)
	f.server.AddTransform(transform.Tools(map[string]transform.ToolConfig{"count": {Name: "total"}}))
	if _, err := f.client.CallTool(t.Context(), "count", map[string]any{"n": 1}); err == nil {
		t.Fatal("a tool renamed away answered from the cache")
	}
}

type retainedEntries struct{ store.Store }

func (retainedEntries) Delete(context.Context, string, string) (bool, error) {
	return false, errors.New("store retention")
}

func TestFailedEvictionKeepsNewResponsesOutsideTheStore(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{Store: retainedEntries{store.NewMemory()}, MaxEntries: 1})
	f.callCount(t, 1)
	f.callCount(t, 2)
	got := f.callCount(t, 2)
	if got != "run 3 for 2" {
		t.Fatalf("second key returned %q", got)
	}
}
