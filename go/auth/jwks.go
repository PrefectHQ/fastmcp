package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/prefectlabs/fastmcp-go/auth/ssrf"
)

const (
	// jwksTTL is how long fetched keys serve tokens before the set is
	// fetched again.
	jwksTTL = time.Hour
	// defaultJWKSRefreshInterval is Python's jwks_refresh_interval.
	defaultJWKSRefreshInterval = 30 * time.Second
	// maxSSRFJWKSSize caps a JWKS body that SSRF protection fetches, as
	// Python caps it.
	maxSSRFJWKSSize = 64 << 10
	// maxJWKSSize caps any other JWKS body, as a guard against a
	// misbehaving endpoint, high enough for any real key set.
	maxJWKSSize = 1 << 20
	// defaultKID is the cache key of a key that has no kid, which a token
	// may name, as in Python.
	defaultKID = "_default"
	// jwksFetchTimeout bounds a refresh, which runs detached from the
	// request that started it.
	jwksFetchTimeout = 30 * time.Second
)

// jwksCache holds the keys of a JWKS with Python's rules: a set serves for
// an hour, a token whose key is not cached fetches the whole set again,
// and fetches, failed ones included, are at least the refresh interval
// apart. A fetched set replaces the cached one.
type jwksCache struct {
	uri      string
	kty      string
	interval time.Duration
	fetch    func(ctx context.Context) ([]byte, error)

	// refreshing holds one token while a refresh runs, so a burst of
	// tokens with a new key costs one fetch. It is held across the fetch;
	// mu is not, so a token whose key is cached never waits for a refresh.
	// It is a channel rather than a mutex so that a test can see a caller
	// waiting on it.
	refreshing chan struct{}
	// mu guards the fields below.
	mu          sync.Mutex
	keys        map[string]any
	fetchedAt   time.Time
	attemptedAt time.Time
	attempted   bool
}

func newJWKSCache(opts JWTOptions, kty string) *jwksCache {
	c := &jwksCache{uri: opts.JWKSURI, kty: kty, interval: opts.JWKSRefreshInterval, refreshing: make(chan struct{}, 1)}
	if c.interval == 0 {
		c.interval = defaultJWKSRefreshInterval
	}
	if opts.SSRFSafe {
		f := &ssrf.Fetcher{MaxSize: maxSSRFJWKSSize, Timeout: 10 * time.Second, OverallTimeout: 30 * time.Second}
		c.fetch = func(ctx context.Context) ([]byte, error) { return f.Fetch(ctx, c.uri) }
		return c
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{
			Transport:     ownTransport(),
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	c.fetch = func(ctx context.Context) ([]byte, error) { return get(ctx, client, c.uri) }
	return c
}

// get fetches uri and returns its body, at most maxJWKSSize bytes, when the
// status is 2xx.
func get(ctx context.Context, client *http.Client, uri string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, uri)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJWKSSize+1))
	if err == nil && len(body) > maxJWKSSize {
		err = fmt.Errorf("the response from %s is larger than %d bytes", uri, maxJWKSSize)
	}
	return body, err
}

// key returns the key for a token whose header names kid: the key with
// that kid, or for a kid that is empty or missing, the only key in the set.
// It looks in the cache before it waits for a refresh, as Python does.
func (c *jwksCache) key(ctx context.Context, kid string) (any, error) {
	if key, ok := c.fresh(kid); ok {
		return key, nil
	}
	c.refreshing <- struct{}{}
	defer func() { <-c.refreshing }()
	// Another refresh may have fetched the key while this one waited.
	if key, ok := c.fresh(kid); ok {
		return key, nil
	}
	c.mu.Lock()
	if c.attempted && time.Since(c.attemptedAt) < c.interval {
		c.mu.Unlock()
		return nil, errors.New("no matching fresh JWKS key; refresh available shortly")
	}
	c.attempted, c.attemptedAt = true, time.Now()
	c.mu.Unlock()
	// The fetch outlives the request that started it: a client that hangs
	// up would otherwise fail the fetch and use up the refresh slot, which
	// keeps a newly rotated key out for the whole refresh interval.
	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), jwksFetchTimeout)
	defer cancel()
	return c.refresh(fetchCtx, kid)
}

// fresh returns the cached key for kid while the set is less than jwksTTL
// old.
func (c *jwksCache) fresh(kid string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.fetchedAt) >= jwksTTL {
		return nil, false
	}
	return c.lookup(kid)
}

func (c *jwksCache) lookup(kid string) (any, bool) {
	if kid != "" {
		key, found := c.keys[kid]
		return key, found
	}
	if len(c.keys) == 1 {
		for _, key := range c.keys {
			return key, true
		}
	}
	return nil, false
}

// refresh fetches the set, replaces the cached keys with the usable ones,
// and returns the token's key. A key of another type than the algorithm's,
// or one that is not valid, is skipped, as RFC 7517 section 5 says, so one
// unusual key does not refuse every token.
func (c *jwksCache) refresh(ctx context.Context, kid string) (any, error) {
	body, err := c.fetch(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch JWKS: %w", err)
	}
	var doc any
	if err = decodeJSON(body, &doc); err != nil {
		return nil, fmt.Errorf("invalid JWKS JSON: %w", err)
	}
	entries, err := jwksEntries(doc)
	if err != nil {
		return nil, err
	}
	keys := map[string]any{}
	skipped := map[string]bool{}
	for _, entry := range entries {
		raw, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		// Python files a skipped key under its kid, which fails the whole
		// set for a kid it cannot hash: a list or an object that is not
		// empty.
		if list, ok := raw["kid"].([]any); ok && len(list) > 0 {
			return nil, errors.New("failed to process JWKS: a key's kid is a list")
		}
		if object, ok := raw["kid"].(map[string]any); ok && len(object) > 0 {
			return nil, errors.New("failed to process JWKS: a key's kid is an object")
		}
		name, _ := raw["kid"].(string)
		key, err := c.parse(raw)
		switch {
		case err != nil:
			skipped[name] = name != ""
		case name != "":
			keys[name] = key
		default:
			keys[defaultKID] = key
		}
	}
	c.mu.Lock()
	c.keys, c.fetchedAt = keys, time.Now()
	key, ok := c.lookup(kid)
	c.mu.Unlock()
	if ok {
		return key, nil
	}
	switch {
	case skipped[kid]:
		return nil, fmt.Errorf("key ID %q found in JWKS but its key type is unsupported", kid)
	case kid != "":
		return nil, fmt.Errorf("key ID %q not found in JWKS", kid)
	case len(keys) > 1:
		return nil, errors.New("multiple keys in JWKS but no key ID (kid) in token")
	}
	return nil, errors.New("no keys found in JWKS")
}

// decodeJSON decodes data that must be one JSON value, with numbers as
// json.Number.
func decodeJSON(data []byte, value any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(value); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("data follows the JSON value")
	}
	return nil
}

// jwksEntries returns the keys member of a JWKS document as Python iterates
// it: missing is empty, a string or an object holds no usable key, and
// anything else, or a document that is not an object, is an error that
// keeps the cached keys.
func jwksEntries(doc any) ([]any, error) {
	object, ok := doc.(map[string]any)
	if !ok {
		return nil, errors.New("failed to process JWKS: the document is not an object")
	}
	keys, present := object["keys"]
	switch k := keys.(type) {
	case []any:
		return k, nil
	case string, map[string]any:
		return nil, nil
	case nil:
		if !present {
			return nil, nil
		}
	}
	return nil, errors.New("failed to process JWKS: keys is not a list")
}

// parse reads a JWK of the algorithm's key type.
func (c *jwksCache) parse(raw map[string]any) (any, error) {
	if raw["kty"] != c.kty {
		return nil, fmt.Errorf("key type %v is incompatible", raw["kty"])
	}
	if err := checkJWK(raw); err != nil {
		return nil, err
	}
	return jwkKey(raw)
}
