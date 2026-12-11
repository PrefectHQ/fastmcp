package oauth

import (
	"context"
	"io"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// A document's jwks_uri is fetched with the limits of document fetches, so
// assertions that each need a new verifier cannot pile up fetches that
// outlive the requests that started them.
func TestJWKSFetchesShareTheDocumentFetchLimits(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		uri  func(i int) string
		want int64
	}{
		{"on one domain", func(int) string { return "https://keys.example.com/jwks" }, cimdMaxDomainFetches},
		{"across domains", func(i int) string { return "https://keys" + strconv.Itoa(i) + ".com/jwks" }, cimdMaxFetches},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				host := &slowHost{release: make(chan struct{})}
				m := NewCIMDManager(CIMDOptions{Fetcher: &CIMDFetcher{send: host.send}, Logger: discardLogger()})
				assertion := unsignedJWT(`{"alg": "RS256", "kid": "k"}`, `{}`)
				var wg sync.WaitGroup
				for i := range 1000 {
					wg.Go(func() {
						// The caller hangs up at once, as an attacker would,
						// and names a token endpoint of its own, so each
						// assertion needs a new verifier.
						ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
						defer cancel()
						client := &Client{ClientID: testDocURL, CIMD: &CIMDDocument{ClientID: testDocURL, TokenEndpointAuthMethod: testAuthMethod, JWKSURI: c.uri(i)}}
						_ = m.ValidatePrivateKeyJWT(ctx, assertion, client, testAudience+"/"+strconv.Itoa(i))
					})
				}
				synctest.Wait()
				running := host.active.Load()
				close(host.release)
				wg.Wait()
				if running != c.want || host.peak.Load() != c.want {
					t.Errorf("running %d, peak %d, want %d", running, host.peak.Load(), c.want)
				}
			})
		})
	}
}

// Many clients' documents are served from one CDN address, so a few
// domains whose fetches are slow must not hold every connection to it:
// holding an address takes 16 domains, each at its own limit.
func TestHoldingASharedAddressTakesManyDomains(t *testing.T) {
	t.Parallel()
	cases := []struct {
		domains  int
		admitted bool
	}{{1, true}, {15, true}, {16, false}}
	for _, c := range cases {
		t.Run(strconv.Itoa(c.domains), func(t *testing.T) {
			t.Parallel()
			var f CIMDFetcher
			cdn := netip.MustParseAddr("203.0.113.1")
			for range c.domains * cimdMaxDomainFetches {
				if _, err := f.admit(cdn); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.admit(cdn); (err == nil) != c.admitted {
				t.Errorf("the next connection = %v, want admitted %v", err, c.admitted)
			}
		})
	}
}

// A full cache of documents that ask to be kept for a year still takes a
// new document, in place of the one stored first, so documents an attacker
// publishes cannot keep another client's out of the cache.
func TestAFullCacheOfLongLivedDocumentsTakesANewOne(t *testing.T) {
	t.Parallel()
	paths := []string{"/attacker-1.json", "/attacker-2.json", "/victim.json"}
	docs := map[string]string{}
	for _, path := range paths {
		docs[path] = documentFor("https://client.example.com" + path)
	}
	host := newDocHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=31536000")
		_, _ = io.WriteString(w, docs[r.URL.Path])
	})
	f := host.fetcher(newTestClock())
	f.maxEntries = 2
	for _, path := range append(paths, "/victim.json") {
		if _, err := f.Fetch(t.Context(), "https://client.example.com"+path); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(host.requestHeaders()); n != 3 {
		t.Errorf("requests = %d, want 3: the victim's document fetched once and then served from the cache", n)
	}
}
