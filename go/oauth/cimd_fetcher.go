package oauth

import (
	"bytes"
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/mail"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/prefectlabs/fastmcp-go/auth/ssrf"
)

// Limits of the document fetch and cache, Python FastMCP's.
const (
	cimdMaxSize        = 5120
	cimdMaxJWKSSize    = 64 << 10
	cimdMaxEntries     = 1000
	cimdDefaultTTL     = time.Hour
	cimdDefaultTimeout = 10 * time.Second
	cimdOverallTimeout = 30 * time.Second
)

// Limits on fetching, which Python FastMCP does not have. Anyone can name
// a document URL on a host that answers slowly, so without them the
// server would hold a connection and a goroutine for each such request,
// even after the client hangs up.
//
// The per-domain limit counts registrable domains, so many hostnames under
// one domain share it, and the per-address limit counts the addresses the
// fetches dial. Many clients' documents share a CDN or static hosting
// address, so the per-address limit is 16 domains' worth: a few slow
// domains on a shared address leave room for the others there, and the
// fetches for new documents still need 4 addresses to hold. Refreshes of
// cached documents have slots of their own, so slow fetches of new
// documents cannot starve them.
const (
	cimdMaxFetches        = 256
	cimdReservedRefreshes = 64
	cimdMaxDomainFetches  = 4
	cimdMaxAddressFetches = 16 * cimdMaxDomainFetches
	cimdMaxFailures       = 1000
	cimdFailureLifetime   = 10 * time.Second
	// cimdMaxStale is how long past its expiry a cached document is still
	// served when it cannot be refreshed.
	cimdMaxStale = time.Hour
)

// errCIMDBusy is the error of a fetch that was not started because too
// many are running.
var errCIMDBusy = errors.New("oauth: too many client ID metadata documents are being fetched")

// A CIMDFetcher fetches client ID metadata documents and caches them, with
// the rules of Python FastMCP's CIMDFetcher. Every fetch goes through
// [ssrf.Fetcher]: https only, no private or loopback addresses, no
// redirects, and at most 5120 bytes. The cache follows the response's
// Cache-Control, Expires, ETag, and Last-Modified headers, with an hour
// for a response that sets no lifetime, and keeps at most 1000 documents,
// dropping the one stored first.
//
// Requests for a URL that is already being fetched wait for that fetch
// rather than starting another. The fetch runs apart from the request that
// started it, so a client that hangs up does not fail it for the others.
// At most 256 fetches of new documents and key sets run at once, plus 64
// refreshes of cached documents; at most 4 run to one registrable domain,
// such as example.com or example.co.uk, and at most 64 connections are
// open to one address. A request past a limit fails without fetching. A
// URL whose fetch failed is not fetched again for 10 seconds; the request
// fails with the same error.
//
// When a cached document has expired and cannot be refreshed, because a
// limit refused the fetch or the host could not be reached or answered
// with an error status, the cached document is served for up to an hour
// past its expiry, unless its response required revalidation. A refresh
// that gets an invalid document fails.
//
// The zero value is ready to use. A CIMDFetcher is safe for concurrent use
// and must not be copied after first use.
type CIMDFetcher struct {
	// Timeout bounds each connect, TLS handshake, read, and write of a
	// fetch. Zero means 10 seconds. The whole fetch is bounded at 30
	// seconds.
	Timeout time.Duration
	// Now returns the current time, which decides whether a cached
	// document is fresh. Nil means time.Now.
	Now func() time.Time

	// send performs the HTTP request. Nil means through an ssrf.Fetcher;
	// tests in this package set it to reach a local server, which the
	// ssrf package refuses.
	send func(ctx context.Context, rawURL string, header http.Header, statuses ...int) (*ssrf.Response, error)
	// maxEntries caps the cache. Zero means cimdMaxEntries.
	maxEntries int
	// maxFailures caps the remembered failures. Zero means
	// cimdMaxFailures.
	maxFailures int

	mu sync.Mutex
	// entries maps a URL to its element in order, whose value is a
	// *cimdCacheEntry; order lists them oldest stored first.
	entries  map[string]*list.Element
	order    *list.List
	inflight map[string]*cimdFetch
	// running counts the fetches running, and hostRunning those to each
	// host.
	running       int
	domainRunning map[string]int
	addressOpen   map[netip.Addr]int
	failures      map[string]cimdFailure
}

// A cimdFailure is a failed fetch, remembered until it may be retried.
type cimdFailure struct {
	err   error
	until time.Time
}

// A cimdCacheEntry is a cached document and what the response said about
// caching it.
type cimdCacheEntry struct {
	url          string
	doc          *CIMDDocument
	etag         string
	lastModified string
	policy       cimdCachePolicy
}

// A cimdCachePolicy is how long a response may be cached, from its
// headers. Python FastMCP's _CIMDCachePolicy.
type cimdCachePolicy struct {
	etag, lastModified string
	expiresAt          time.Time
	freshness          time.Duration
	noStore            bool
	mustRevalidate     bool
}

// A cimdFetch is a fetch in progress, which every request for its URL
// waits for.
type cimdFetch struct {
	done chan struct{}
	doc  *CIMDDocument
	err  error
}

func (f *CIMDFetcher) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

// Fetch returns the document at clientIDURL: from the cache while it is
// fresh, and otherwise fetched, revalidated with If-None-Match and
// If-Modified-Since when the cached copy has an ETag or Last-Modified, and
// checked. A document whose client_id is not clientIDURL, ignoring
// trailing slashes, is refused. An error wraps [ErrInvalidCIMD] for the
// document's content, [ssrf.ErrUnsafeURL] for a URL that may not be
// fetched, or [ssrf.ErrFetch] for a fetch that failed; when ctx ends
// first, Fetch returns its error and the fetch goes on for later requests.
func (f *CIMDFetcher) Fetch(ctx context.Context, clientIDURL string) (*CIMDDocument, error) {
	f.mu.Lock()
	f.initLocked()
	now := f.now()
	cached := f.lookupLocked(clientIDURL)
	if cached != nil && !cached.policy.mustRevalidate && now.Before(cached.policy.expiresAt) {
		f.mu.Unlock()
		return cached.doc.clone(), nil
	}
	// stale is the cached document that may stand in for one that cannot
	// be fetched, or nil.
	var stale *CIMDDocument
	if cached != nil && !cached.policy.mustRevalidate && now.Before(cached.policy.expiresAt.Add(cimdMaxStale)) {
		stale = cached.doc
	}
	if failure, ok := f.failures[clientIDURL]; ok && now.Before(failure.until) {
		f.mu.Unlock()
		return serveStale(stale, failure.err)
	}
	call, running := f.inflight[clientIDURL]
	if !running {
		domain := fetchDomain(clientIDURL)
		limit := cimdMaxFetches
		if cached != nil {
			limit += cimdReservedRefreshes
		}
		if f.running >= limit || f.domainRunning[domain] >= cimdMaxDomainFetches {
			f.mu.Unlock()
			return serveStale(stale, errCIMDBusy)
		}
		f.running++
		f.domainRunning[domain]++
		call = &cimdFetch{done: make(chan struct{})}
		f.inflight[clientIDURL] = call
		// The fetch keeps ctx's values but not its cancellation, and has
		// its own deadline instead.
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cimdOverallTimeout)
		go func() {
			defer cancel()
			call.doc, call.err = f.refresh(fetchCtx, clientIDURL)
			f.mu.Lock()
			delete(f.inflight, clientIDURL)
			f.finishLocked(domain)
			// A busy refusal says nothing about the host, so it is not
			// remembered.
			if call.err != nil && !errors.Is(call.err, errCIMDBusy) {
				f.rememberFailureLocked(clientIDURL, call.err)
			} else if call.err == nil {
				delete(f.failures, clientIDURL)
			}
			f.mu.Unlock()
			close(call.done)
		}()
	}
	f.mu.Unlock()
	select {
	case <-call.done:
		if call.err != nil {
			return serveStale(stale, call.err)
		}
		return call.doc.clone(), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// finishLocked gives back the slots of a fetch to domain.
func (f *CIMDFetcher) finishLocked(domain string) {
	f.running--
	if f.domainRunning[domain]--; f.domainRunning[domain] == 0 {
		delete(f.domainRunning, domain)
	}
}

// fetchJWKS fetches the key set at a document's jwks_uri with the limits
// of a fetch of a new document: a slot of those for new documents, one of
// its registrable domain's, and its connections counted against the
// address limit. The verifier runs it apart from the request, so without
// them assertions that each need a new verifier would each hold a
// connection for up to 30 seconds after the client hung up.
func (f *CIMDFetcher) fetchJWKS(ctx context.Context, rawURL string) ([]byte, error) {
	domain := fetchDomain(rawURL)
	f.mu.Lock()
	f.initLocked()
	if f.running >= cimdMaxFetches || f.domainRunning[domain] >= cimdMaxDomainFetches {
		f.mu.Unlock()
		return nil, errCIMDBusy
	}
	f.running++
	f.domainRunning[domain]++
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.finishLocked(domain)
	}()
	send := f.send
	if send == nil {
		fetcher := &ssrf.Fetcher{MaxSize: cimdMaxJWKSSize, Timeout: f.timeout(), OverallTimeout: cimdOverallTimeout, Admit: f.admit}
		send = fetcher.FetchResponse
	}
	resp, err := send(ctx, rawURL, nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// A cimdJWKSTransport serves the key set requests of the verifier for one
// jwks_uri through fetchJWKS. It fetches uri, the one URL the verifier asks
// for.
type cimdJWKSTransport struct {
	fetcher *CIMDFetcher
	uri     string
}

func (t cimdJWKSTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := t.fetcher.fetchJWKS(req.Context(), t.uri)
	if err != nil {
		return nil, err
	}
	return &http.Response{
		Status:        "200 OK",
		StatusCode:    http.StatusOK,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{},
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}, nil
}

func (f *CIMDFetcher) initLocked() {
	if f.entries == nil {
		f.entries, f.order, f.inflight = map[string]*list.Element{}, list.New(), map[string]*cimdFetch{}
		f.domainRunning, f.addressOpen, f.failures = map[string]int{}, map[netip.Addr]int{}, map[string]cimdFailure{}
	}
}

// serveStale returns stale in place of a fetch that failed with err, when
// there is a stale document and err is a refusal or a failure to reach
// the host; otherwise it returns err. An invalid document, or a URL that
// is no longer safe to fetch, is an answer about the client, not an
// outage, so the stale document does not stand in for it.
func serveStale(stale *CIMDDocument, err error) (*CIMDDocument, error) {
	if stale != nil && (errors.Is(err, errCIMDBusy) || errors.Is(err, ssrf.ErrFetch)) && !errors.Is(err, ErrInvalidCIMD) {
		return stale.clone(), nil
	}
	return nil, err
}

// fetchDomain returns the registrable domain of the host a fetch of rawURL
// connects to, such as example.co.uk for a.b.example.co.uk, for the limit
// on fetches to one domain. A host that is an address, or is itself a
// public suffix, is its own domain.
func fetchDomain(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	host := strings.ToLower(u.Hostname())
	domain, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return host
	}
	return domain
}

// admit counts a connection a fetch is about to open to addr, and refuses
// it when cimdMaxAddressFetches are already open. It is the ssrf.Fetcher's
// Admit, which sees the address the fetch dials.
func (f *CIMDFetcher) admit(addr netip.Addr) (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.initLocked()
	if f.addressOpen[addr] >= cimdMaxAddressFetches {
		return nil, errCIMDBusy
	}
	f.addressOpen[addr]++
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.addressOpen[addr]--; f.addressOpen[addr] == 0 {
			delete(f.addressOpen, addr)
		}
	}, nil
}

// rememberFailureLocked remembers that a fetch of rawURL failed, so it is
// not fetched again for a while. When the table is full of failures that
// have not expired, it is not remembered.
func (f *CIMDFetcher) rememberFailureLocked(rawURL string, err error) {
	now := f.now()
	limit := f.maxFailures
	if limit <= 0 {
		limit = cimdMaxFailures
	}
	if len(f.failures) >= limit {
		for key, failure := range f.failures {
			if !now.Before(failure.until) {
				delete(f.failures, key)
			}
		}
	}
	if len(f.failures) < limit {
		f.failures[rawURL] = cimdFailure{err: err, until: now.Add(cimdFailureLifetime)}
	}
}

func (f *CIMDFetcher) lookupLocked(rawURL string) *cimdCacheEntry {
	if el, ok := f.entries[rawURL]; ok {
		entry, _ := el.Value.(*cimdCacheEntry)
		return entry
	}
	return nil
}

// refresh fetches the document, revalidating the cached copy when it can,
// and updates the cache. The lock is not held while the request runs.
func (f *CIMDFetcher) refresh(ctx context.Context, clientIDURL string) (*CIMDDocument, error) {
	f.mu.Lock()
	cached := f.lookupLocked(clientIDURL)
	f.mu.Unlock()

	header := http.Header{}
	statuses := []int{http.StatusOK}
	if cached != nil {
		if cached.etag != "" {
			header.Set("If-None-Match", cached.etag)
		}
		if cached.lastModified != "" {
			header.Set("If-Modified-Since", cached.lastModified)
		}
		if len(header) > 0 {
			statuses = append(statuses, http.StatusNotModified)
		}
	}
	resp, err := f.sender()(ctx, clientIDURL, header, statuses...)
	if err != nil {
		return nil, fmt.Errorf("oauth: cannot fetch the client ID metadata document %s: %w", clientIDURL, err)
	}

	now := f.now()
	if resp.StatusCode == http.StatusNotModified {
		// A 304 is only accepted with a cached copy to revalidate. It may
		// leave out headers that did not change, so without its own
		// freshness headers the cached lifetime carries over.
		policy := cimdCachePolicy{
			expiresAt:      now.Add(cached.policy.freshness),
			freshness:      cached.policy.freshness,
			mustRevalidate: cached.policy.mustRevalidate,
		}
		if hasFreshnessHeaders(resp.Header) {
			policy = parseCachePolicy(resp.Header, now)
		}
		f.store(&cimdCacheEntry{
			url:          clientIDURL,
			doc:          cached.doc,
			etag:         cmpOr(policy.etag, cached.etag),
			lastModified: cmpOr(policy.lastModified, cached.lastModified),
			policy:       policy,
		})
		return cached.doc, nil
	}

	policy := parseCachePolicy(resp.Header, now)
	doc, err := ParseCIMDDocument(resp.Body)
	if err != nil {
		return nil, err
	}
	if strings.TrimRight(doc.ClientID, "/") != strings.TrimRight(clientIDURL, "/") {
		return nil, fmt.Errorf("%w: CIMD client_id mismatch: document says %q but was fetched from %q", ErrInvalidCIMD, doc.ClientID, clientIDURL)
	}
	if doc.JWKSURI != "" {
		if err := checkJWKSURI(doc.JWKSURI); err != nil {
			return nil, fmt.Errorf("%w: CIMD jwks_uri failed SSRF validation: %w", ErrInvalidCIMD, err)
		}
	}
	f.store(&cimdCacheEntry{url: clientIDURL, doc: doc, etag: policy.etag, lastModified: policy.lastModified, policy: policy})
	return doc, nil
}

func (f *CIMDFetcher) sender() func(context.Context, string, http.Header, ...int) (*ssrf.Response, error) {
	if f.send != nil {
		return f.send
	}
	fetcher := &ssrf.Fetcher{MaxSize: cimdMaxSize, Timeout: f.timeout(), OverallTimeout: cimdOverallTimeout, RequirePath: true, Admit: f.admit}
	return fetcher.FetchResponse
}

func (f *CIMDFetcher) timeout() time.Duration {
	if f.Timeout <= 0 {
		return cimdDefaultTimeout
	}
	return f.Timeout
}

// store caches an entry, or drops the URL's entry when the response said
// no-store. A URL already cached keeps its place in the eviction order,
// as a Python dict keeps a key's place when its value is replaced.
func (f *CIMDFetcher) store(entry *cimdCacheEntry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	el, exists := f.entries[entry.url]
	switch {
	case entry.policy.noStore:
		if exists {
			f.order.Remove(el)
			delete(f.entries, entry.url)
		}
	case exists:
		el.Value = entry
	default:
		f.entries[entry.url] = f.order.PushBack(entry)
	}
	limit := f.maxEntries
	if limit <= 0 {
		limit = cimdMaxEntries
	}
	for f.order.Len() > limit {
		oldest := f.order.Front()
		evicted, _ := f.order.Remove(oldest).(*cimdCacheEntry)
		delete(f.entries, evicted.url)
	}
}

// checkJWKSURI refuses a jwks_uri that the JWKS fetch would refuse without
// resolving it: one that is not https, has no host, or names an address
// literal that ssrf.IsAllowed refuses. The fetch itself checks the
// addresses a name resolves to, each time it runs.
func checkJWKSURI(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return errors.New("invalid URL")
	case u.Scheme != "https":
		return errors.New("URL must use HTTPS, got: " + u.Scheme)
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !ssrf.IsAllowed(ip) {
		return errors.New("URL names a blocked IP address")
	}
	return nil
}

// hasFreshnessHeaders reports whether a response sets its own lifetime.
func hasFreshnessHeaders(h http.Header) bool {
	_, cc := h["Cache-Control"]
	_, exp := h["Expires"]
	return cc || exp
}

// parseCachePolicy reads the caching headers of a response received at
// now, as Python FastMCP's _parse_cache_policy does: max-age wins over
// Expires, a response with neither lasts an hour, no-store keeps it out of
// the cache, and no-cache makes each use revalidate it.
func parseCachePolicy(h http.Header, now time.Time) cimdCachePolicy {
	policy := cimdCachePolicy{
		etag:         strings.Join(h.Values("Etag"), ", "),
		lastModified: strings.Join(h.Values("Last-Modified"), ", "),
	}
	var maxAge *time.Duration
	maxAgeSeen := false
	for part := range strings.SplitSeq(strings.Join(h.Values("Cache-Control"), ", "), ",") {
		directive := strings.ToLower(strings.TrimFunc(part, isPythonSpace))
		switch {
		case directive == "no-store":
			policy.noStore = true
		case directive == "no-cache":
			policy.mustRevalidate = true
		case !maxAgeSeen && strings.HasPrefix(directive, "max-age="):
			// Only the first max-age counts, even when it does not parse.
			maxAgeSeen = true
			if seconds, ok := pythonInt(strings.TrimFunc(directive[len("max-age="):], isPythonSpace)); ok {
				age := time.Duration(max(0, seconds)) * time.Second
				maxAge = &age
			}
		}
	}
	switch {
	case maxAge != nil:
		policy.expiresAt = now.Add(*maxAge)
	case h.Get("Expires") != "":
		expires, err := parseHTTPDate(strings.Join(h.Values("Expires"), ", "))
		policy.expiresAt = expires
		if err != nil {
			policy.expiresAt = now.Add(cimdDefaultTTL)
		}
	default:
		policy.expiresAt = now.Add(cimdDefaultTTL)
	}
	policy.freshness = max(0, policy.expiresAt.Sub(now))
	return policy
}

// maxAgeSeconds caps max-age so that the lifetime fits a time.Duration;
// it is still close to three centuries.
const maxAgeSeconds = math.MaxInt64 / int64(time.Second)

// pythonInt reads a decimal integer as Python's int() does: an optional
// sign, then ASCII digits with single underscores between them. A value
// beyond maxAgeSeconds reads as maxAgeSeconds, or its negative.
func pythonInt(s string) (int64, bool) {
	negative := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		negative, s = s[0] == '-', s[1:]
	}
	if s == "" || s[0] == '_' || s[len(s)-1] == '_' || strings.Contains(s, "__") {
		return 0, false
	}
	var value int64
	for _, c := range []byte(strings.ReplaceAll(s, "_", "")) {
		if c < '0' || c > '9' {
			return 0, false
		}
		value = min(value*10+int64(c-'0'), maxAgeSeconds)
	}
	if negative {
		value = -value
	}
	return value, true
}

// parseHTTPDate reads an Expires date as Python's parsedate_to_datetime
// does, in the RFC 5322 form or the other forms HTTP allows.
func parseHTTPDate(s string) (time.Time, error) {
	if t, err := mail.ParseDate(s); err == nil {
		return t, nil
	}
	return http.ParseTime(s)
}
