package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prefectlabs/fastmcp-go/auth/ssrf"
)

func TestCIMDCachePolicyMatchesPythonVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Cache []struct {
			Headers           map[string]string `json:"headers"`
			Now               float64           `json:"now"`
			ExpiresAt         float64           `json:"expires_at"`
			FreshnessLifetime float64           `json:"freshness_lifetime"`
			NoStore           bool              `json:"no_store"`
			MustRevalidate    bool              `json:"must_revalidate"`
			ETag              *string           `json:"etag"`
			LastModified      *string           `json:"last_modified"`
		} `json:"cache"`
	}
	data, err := os.ReadFile("testdata/cimd.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, v := range vectors.Cache {
		name, _ := json.Marshal(v.Headers)
		t.Run(string(name), func(t *testing.T) {
			t.Parallel()
			header := http.Header{}
			for k, value := range v.Headers {
				header.Set(k, value)
			}
			p := parseCachePolicy(header, unixSeconds(v.Now))
			got := [4]any{seconds(p.expiresAt), p.freshness.Seconds(), p.noStore, p.mustRevalidate}
			want := [4]any{v.ExpiresAt, v.FreshnessLifetime, v.NoStore, v.MustRevalidate}
			if got != want {
				t.Errorf("expires, freshness, no-store, must-revalidate = %v, want %v", got, want)
			}
			if p.etag != deref(v.ETag) || p.lastModified != deref(v.LastModified) {
				t.Errorf("validators = %q, %q, want %q, %q", p.etag, p.lastModified, deref(v.ETag), deref(v.LastModified))
			}
		})
	}
}

func unixSeconds(s float64) time.Time { return time.Unix(0, int64(s*1e9)).UTC() }

func seconds(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func TestCIMDCachePolicyReadsHeadersAsPythonDoes(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	cases := map[string]struct {
		header http.Header
		want   time.Duration
	}{
		"first max-age wins":        {http.Header{"Cache-Control": {"max-age=10, max-age=20"}}, 10 * time.Second},
		"an invalid first max-age":  {http.Header{"Cache-Control": {"max-age=x, max-age=20"}}, time.Hour},
		"split over two headers":    {http.Header{"Cache-Control": {"public", "max-age=30"}}, 30 * time.Second},
		"a signed max-age":          {http.Header{"Cache-Control": {"max-age=+15"}}, 15 * time.Second},
		"underscores":               {http.Header{"Cache-Control": {"max-age=1_0"}}, 10 * time.Second},
		"space after the equals":    {http.Header{"Cache-Control": {"max-age= 5"}}, 5 * time.Second},
		"a huge max-age":            {http.Header{"Cache-Control": {"max-age=99999999999999999999"}}, time.Duration(maxAgeSeconds) * time.Second},
		"an asctime Expires":        {http.Header{"Expires": {"Tue Nov 14 22:14:20 2023"}}, time.Minute},
		"an Expires with an offset": {http.Header{"Expires": {"Tue, 14 Nov 2023 23:14:20 +0100"}}, time.Minute},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := parseCachePolicy(c.header, now).freshness; got != c.want {
				t.Errorf("freshness = %v, want %v", got, c.want)
			}
		})
	}
}

func TestPythonIntReadsWhatPythonIntReads(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		value int64
		ok    bool
	}{
		"5": {5, true}, "-5": {-5, true}, "+5": {5, true}, "1_000": {1000, true}, "007": {7, true},
		"": {0, false}, "-": {0, false}, "_1": {0, false}, "1_": {0, false}, "1__0": {0, false},
		"1.5": {0, false}, "0x10": {0, false}, "--5": {0, false}, "5 5": {0, false},
	}
	for s, c := range cases {
		if value, ok := pythonInt(s); value != c.value || ok != c.ok {
			t.Errorf("pythonInt(%q) = %d, %v, want %d, %v", s, value, ok, c.value, c.ok)
		}
	}
}

// heldFetcher returns a fetcher whose requests wait for release, counting
// them, and answer with the test document.
func heldFetcher(release <-chan struct{}, requests *atomic.Int32) *CIMDFetcher {
	return &CIMDFetcher{send: func(ctx context.Context, rawURL string, _ http.Header, _ ...int) (*ssrf.Response, error) {
		requests.Add(1)
		select {
		case <-release:
			return &ssrf.Response{Body: []byte(documentFor(rawURL)), StatusCode: http.StatusOK, Header: http.Header{}}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
}

func TestCIMDFetchSharesOneRequestAmongConcurrentCallers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var requests atomic.Int32
		f := heldFetcher(release, &requests)
		results := make(chan error, 3)
		for range 3 {
			go func() {
				_, err := f.Fetch(t.Context(), testDocURL)
				results <- err
			}()
		}
		synctest.Wait()
		close(release)
		for range 3 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		if n := requests.Load(); n != 1 {
			t.Errorf("requests = %d, want 1", n)
		}
	})
}

func TestCIMDFetchOutlivesACallerThatGivesUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var requests atomic.Int32
		f := heldFetcher(release, &requests)
		ctx, cancel := context.WithCancel(t.Context())
		result := make(chan error, 1)
		go func() {
			_, err := f.Fetch(ctx, testDocURL)
			result <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatalf("Fetch = %v, want context.Canceled", err)
		}
		close(release)
		synctest.Wait()
		if doc, err := f.Fetch(t.Context(), testDocURL); err != nil || doc.ClientID != testDocURL {
			t.Errorf("Fetch after the first caller left = %+v, %v, want the cached document", doc, err)
		}
		if n := requests.Load(); n != 1 {
			t.Errorf("requests = %d, want 1", n)
		}
	})
}

func TestCIMDFetchGivesUpAfterItsOwnDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var requests atomic.Int32
		f := heldFetcher(make(chan struct{}), &requests)
		start := time.Now()
		_, err := f.Fetch(context.Background(), testDocURL)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != cimdOverallTimeout {
			t.Errorf("Fetch = %v after %v, want the deadline after %v", err, time.Since(start), cimdOverallTimeout)
		}
	})
}
