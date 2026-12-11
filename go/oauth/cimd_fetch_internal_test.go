package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/auth/ssrf"
)

// A testClock is a clock that moves only when a test advances it. It
// starts far in the future, so that a signed assertion whose times are
// relative to it is never expired by the wall clock the JWT verifier
// reads.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock() *testClock {
	return &testClock{now: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// A docHost serves documents over TLS for any host below example.com, which
// the test server's certificate names, and records the requests it gets.
// It stands in for the ssrf package's fetch, which refuses the loopback
// address the test server listens on.
type docHost struct {
	client *http.Client

	mu       sync.Mutex
	handler  http.HandlerFunc
	requests []http.Header
}

func newDocHost(t *testing.T, handler http.HandlerFunc) *docHost {
	t.Helper()
	h := &docHost{handler: handler}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.requests = append(h.requests, r.Header.Clone())
		handler := h.handler
		h.mu.Unlock()
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	transport, _ := srv.Client().Transport.(*http.Transport)
	transport = transport.Clone()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	h.client = &http.Client{Transport: transport}
	return h
}

// serve replaces the handler.
func (h *docHost) serve(handler http.HandlerFunc) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.handler = handler
}

func (h *docHost) requestHeaders() []http.Header {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.requests)
}

// send fetches as ssrf.Fetcher.FetchResponse does, from the test server.
func (h *docHost) send(ctx context.Context, rawURL string, header http.Header, statuses ...int) (*ssrf.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil) //nolint:gosec // The URL is the test server's.
	if err != nil {
		return nil, err
	}
	req.Header = header
	resp, err := h.client.Do(req) //nolint:gosec // The URL is the test server's.
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ssrf.ErrFetch, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if !slices.Contains(statuses, resp.StatusCode) {
		return nil, fmt.Errorf("%w: HTTP %d", ssrf.ErrFetch, resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	return &ssrf.Response{Body: body, StatusCode: resp.StatusCode, Header: resp.Header}, err
}

func (h *docHost) fetcher(clock *testClock) *CIMDFetcher {
	return &CIMDFetcher{Now: clock.Now, send: h.send}
}

const testDocURL = "https://client.example.com/oauth/client.json"

// documentFor returns a valid document whose client_id is rawURL.
func documentFor(rawURL string) string {
	return `{"client_id": "` + rawURL + `", "client_name": "Example", "redirect_uris": ["http://localhost:*/callback"]}`
}

// respond returns a handler that answers with body and the headers in
// pairs.
func respond(body string, headers ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i < len(headers); i += 2 {
			w.Header().Set(headers[i], headers[i+1])
		}
		_, _ = io.WriteString(w, body)
	}
}

func TestCIMDFetchChecksClientIDAgainstURLAsPythonDoes(t *testing.T) {
	t.Parallel()
	var vectors struct {
		URL       string `json:"url"`
		Documents []struct {
			Name       string          `json:"name"`
			Document   json.RawMessage `json:"document"`
			Valid      bool            `json:"valid"`
			MatchesURL bool            `json:"matches_url"`
		} `json:"documents"`
	}
	data, err := os.ReadFile("testdata/cimd.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, v := range vectors.Documents {
		if !v.Valid {
			continue
		}
		t.Run(v.Name, func(t *testing.T) {
			t.Parallel()
			host := newDocHost(t, respond(string(v.Document)))
			doc, err := host.fetcher(newTestClock()).Fetch(t.Context(), vectors.URL)
			if (err == nil) != v.MatchesURL {
				t.Errorf("Fetch = %+v, %v, want accepted %v", doc, err, v.MatchesURL)
			}
		})
	}
}

func TestCIMDFetchRefusesDocuments(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		body   string
		status int
		want   error
	}{
		"not JSON":               {body: "<html>", want: ErrInvalidCIMD},
		"invalid":                {body: `{"client_id": "` + testDocURL + `"}`, want: ErrInvalidCIMD},
		"another client":         {body: documentFor("https://other.example.com/oauth/client.json"), want: ErrInvalidCIMD},
		"jwks_uri on loopback":   {body: withMember(documentFor(testDocURL), `"jwks_uri": "https://127.0.0.1/jwks"`), want: ErrInvalidCIMD},
		"jwks_uri over http":     {body: withMember(documentFor(testDocURL), `"jwks_uri": "http://client.example.com/jwks"`), want: ErrInvalidCIMD},
		"jwks_uri with bad path": {body: withMember(documentFor(testDocURL), `"jwks_uri": "https://client.example.com/%zz"`), want: ErrInvalidCIMD},
		"server error":           {body: "oops", status: http.StatusInternalServerError, want: ssrf.ErrFetch},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			host := newDocHost(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(cmpOrInt(c.status, http.StatusOK))
				_, _ = io.WriteString(w, c.body)
			})
			doc, err := host.fetcher(newTestClock()).Fetch(t.Context(), testDocURL)
			if !errors.Is(err, c.want) {
				t.Errorf("Fetch = %+v, %v, want %v", doc, err, c.want)
			}
		})
	}
}

func cmpOrInt(n, fallback int) int {
	if n == 0 {
		return fallback
	}
	return n
}

// withMember adds a member to a JSON object.
func withMember(object, member string) string {
	return object[:len(object)-1] + ", " + member + "}"
}

func TestCIMDFetchAcceptsAPublicJWKSURI(t *testing.T) {
	t.Parallel()
	host := newDocHost(t, respond(withMember(documentFor(testDocURL), `"jwks_uri": "https://93.184.215.14/jwks"`)))
	doc, err := host.fetcher(newTestClock()).Fetch(t.Context(), testDocURL)
	if err != nil || doc.JWKSURI != "https://93.184.215.14/jwks" {
		t.Errorf("Fetch = %+v, %v, want the document", doc, err)
	}
}

func TestCIMDFetchGoesThroughTheSSRFFetcher(t *testing.T) {
	t.Parallel()
	for _, f := range []*CIMDFetcher{{}, {Timeout: time.Second}} {
		doc, err := f.Fetch(t.Context(), "https://127.0.0.1/oauth/client.json")
		if !errors.Is(err, ssrf.ErrUnsafeURL) {
			t.Errorf("Fetch = %+v, %v, want ssrf.ErrUnsafeURL", doc, err)
		}
	}
}

// fetchCount fetches the test document and returns how many requests the
// host has had.
func fetchCount(t *testing.T, f *CIMDFetcher, host *docHost) int {
	t.Helper()
	if _, err := f.Fetch(t.Context(), testDocURL); err != nil {
		t.Fatal(err)
	}
	return len(host.requestHeaders())
}

func TestCIMDFetchCachesUntilTheDocumentExpires(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		headers []string
		// fresh is how long the document is served from the cache.
		fresh time.Duration
	}{
		"max-age":        {headers: []string{"Cache-Control", "max-age=60"}, fresh: 60 * time.Second},
		"no headers":     {fresh: time.Hour},
		"expires":        {headers: []string{"Expires", "Sat, 01 Jan 2100 00:02:00 GMT"}, fresh: 2 * time.Minute},
		"no-store":       {headers: []string{"Cache-Control", "no-store"}},
		"no-cache":       {headers: []string{"Cache-Control", "no-cache"}},
		"max-age of 0":   {headers: []string{"Cache-Control", "max-age=0"}},
		"expired header": {headers: []string{"Expires", "Fri, 31 Dec 2099 00:00:00 GMT"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := newTestClock()
			host := newDocHost(t, respond(documentFor(testDocURL), c.headers...))
			f := host.fetcher(clock)
			fetchCount(t, f, host)
			if c.fresh > 0 {
				clock.Advance(c.fresh - time.Second)
				if n := fetchCount(t, f, host); n != 1 {
					t.Errorf("requests while fresh = %d, want 1", n)
				}
				clock.Advance(time.Second)
			}
			if n := fetchCount(t, f, host); n != 2 {
				t.Errorf("requests once stale = %d, want 2", n)
			}
		})
	}
}

func TestCIMDFetchRevalidatesWithTheValidatorsItHas(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		headers []string
		want    http.Header
	}{
		"etag":          {headers: []string{"ETag", `"v1"`}, want: http.Header{"If-None-Match": {`"v1"`}}},
		"last-modified": {headers: []string{"Last-Modified", "Fri, 31 Dec 2099 00:00:00 GMT"}, want: http.Header{"If-Modified-Since": {"Fri, 31 Dec 2099 00:00:00 GMT"}}},
		"both":          {headers: []string{"ETag", `"v1"`, "Last-Modified", "Fri, 31 Dec 2099 00:00:00 GMT"}, want: http.Header{"If-None-Match": {`"v1"`}, "If-Modified-Since": {"Fri, 31 Dec 2099 00:00:00 GMT"}}},
		"neither":       {want: http.Header{}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := newTestClock()
			host := newDocHost(t, respond(documentFor(testDocURL), append([]string{"Cache-Control", "no-cache"}, c.headers...)...))
			f := host.fetcher(clock)
			fetchCount(t, f, host)
			fetchCount(t, f, host)
			got := host.requestHeaders()[1]
			for _, name := range []string{"If-None-Match", "If-Modified-Since"} {
				if !slices.Equal(got.Values(name), c.want.Values(name)) {
					t.Errorf("%s = %q, want %q", name, got.Values(name), c.want.Values(name))
				}
			}
		})
	}
}

// notModified answers 304 with the headers in pairs.
func notModified(headers ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i < len(headers); i += 2 {
			w.Header().Set(headers[i], headers[i+1])
		}
		w.WriteHeader(http.StatusNotModified)
	}
}

func TestCIMDFetchKeepsTheCachedLifetimeOnABare304(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	host := newDocHost(t, respond(documentFor(testDocURL), "Cache-Control", "max-age=60", "ETag", `"v1"`))
	f := host.fetcher(clock)
	fetchCount(t, f, host)
	host.serve(notModified())
	clock.Advance(time.Minute)
	if doc, err := f.Fetch(t.Context(), testDocURL); err != nil || doc.ClientName != "Example" {
		t.Fatalf("Fetch after 304 = %+v, %v, want the cached document", doc, err)
	}
	clock.Advance(59 * time.Second)
	if n := fetchCount(t, f, host); n != 2 {
		t.Errorf("requests within the renewed lifetime = %d, want 2", n)
	}
	clock.Advance(time.Second)
	fetchCount(t, f, host)
	if got := host.requestHeaders()[2].Get("If-None-Match"); got != `"v1"` {
		t.Errorf("If-None-Match after a bare 304 = %q, want the first ETag", got)
	}
}

func TestCIMDFetchTakesTheLifetimeAndValidatorsOfA304(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	host := newDocHost(t, respond(documentFor(testDocURL), "Cache-Control", "no-cache", "ETag", `"v1"`))
	f := host.fetcher(clock)
	fetchCount(t, f, host)
	host.serve(notModified("Cache-Control", "max-age=10", "ETag", `"v2"`))
	fetchCount(t, f, host)
	clock.Advance(9 * time.Second)
	if n := fetchCount(t, f, host); n != 2 {
		t.Errorf("requests within the 304's lifetime = %d, want 2", n)
	}
	clock.Advance(time.Second)
	fetchCount(t, f, host)
	if got := host.requestHeaders()[2].Get("If-None-Match"); got != `"v2"` {
		t.Errorf("If-None-Match = %q, want the 304's ETag", got)
	}
}

func TestCIMDFetchDropsTheCachedDocumentOnANoStore304(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	host := newDocHost(t, respond(documentFor(testDocURL), "Cache-Control", "no-cache", "ETag", `"v1"`))
	f := host.fetcher(clock)
	fetchCount(t, f, host)
	host.serve(notModified("Cache-Control", "no-store"))
	fetchCount(t, f, host)
	host.serve(respond(documentFor(testDocURL)))
	fetchCount(t, f, host)
	if got := host.requestHeaders()[2].Get("If-None-Match"); got != "" {
		t.Errorf("If-None-Match after no-store = %q, want none", got)
	}
}

func TestCIMDFetchEvictsTheDocumentStoredFirst(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	docs := map[string]string{}
	for _, name := range []string{"a", "b", "c"} {
		docs["/"+name+".json"] = documentFor("https://client.example.com/" + name + ".json")
	}
	host := newDocHost(t, func(w http.ResponseWriter, r *http.Request) {
		// a.json is stale at once, so fetching it again replaces it.
		if r.URL.Path == "/a.json" {
			w.Header().Set("Cache-Control", "max-age=0")
		}
		_, _ = io.WriteString(w, docs[r.URL.Path])
	})
	f := host.fetcher(clock)
	f.maxEntries = 2
	// Replacing a cached document keeps its place, so c evicts a, which
	// was stored first, and b stays.
	steps := []struct {
		path     string
		requests int
	}{{"/a.json", 1}, {"/b.json", 2}, {"/a.json", 3}, {"/c.json", 4}, {"/b.json", 4}, {"/a.json", 5}}
	for _, s := range steps {
		if _, err := f.Fetch(t.Context(), "https://client.example.com"+s.path); err != nil {
			t.Fatal(err)
		}
		if n := len(host.requestHeaders()); n != s.requests {
			t.Fatalf("after %s, requests = %d, want %d", s.path, n, s.requests)
		}
	}
}

func TestCIMDFetchReturnsACopyOfTheCachedDocument(t *testing.T) {
	t.Parallel()
	host := newDocHost(t, respond(documentFor(testDocURL)))
	f := host.fetcher(newTestClock())
	first, err := f.Fetch(t.Context(), testDocURL)
	if err != nil {
		t.Fatal(err)
	}
	first.RedirectURIs[0] = "https://attacker.example/cb"
	second, err := f.Fetch(t.Context(), testDocURL)
	if err != nil || second.RedirectURIs[0] != "http://localhost:*/callback" {
		t.Errorf("Fetch = %+v, %v, want the document as served", second, err)
	}
}
