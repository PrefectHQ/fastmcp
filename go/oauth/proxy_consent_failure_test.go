package oauth_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store"
)

// A store failure on the consent page answers 500, with no redirect.
func TestConsentPageReportsStoreFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, op, collection string
		step                 func(b *browser, form consentForm, path string) int
	}{
		{"reading the transaction", "get", "mcp-oauth-transactions", func(b *browser, _ consentForm, path string) int {
			return b.do(http.MethodGet, path, nil).Code
		}},
		{"storing the CSRF token", "put", "mcp-consent-csrf-tokens", func(b *browser, _ consentForm, path string) int {
			return b.do(http.MethodGet, path, nil).Code
		}},
		{"reading the client", "get", "mcp-oauth-proxy-clients", func(b *browser, _ consentForm, path string) int {
			return b.do(http.MethodGet, path, nil).Code
		}},
		{"reading the CSRF token", "get", "mcp-consent-csrf-tokens", func(b *browser, form consentForm, _ string) int {
			return b.submit(form, "approve").Code
		}},
		{"spending the CSRF token", "delete", "mcp-consent-csrf-tokens", func(b *browser, form consentForm, _ string) int {
			return b.submit(form, "approve").Code
		}},
		{"recording the approval", "put", "mcp-oauth-transactions", func(b *browser, form consentForm, _ string) int {
			return b.submit(form, "approve").Code
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := &armedStore{Memory: store.NewMemory()}
			f := consentFixture(t, func(o *oauth.ProxyOptions) { o.Store = s })
			b := newBrowser(f)
			path := b.start(f.registerClient())
			form := b.render(path)
			s.arm(c.op, c.collection)
			if got := c.step(b, form, path); got != http.StatusInternalServerError {
				t.Errorf("status = %d, want 500", got)
			}
		})
	}
}

func TestConsentPageRefusesAMalformedForm(t *testing.T) {
	t.Parallel()
	f := consentFixture(t)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://localhost:8000/consent", strings.NewReader("x"))
	req.Header.Set("Content-Type", "multipart/form-data")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rec.Code)
	}
}

// racedStore is a memory store in which another request always deletes
// a record of collection first, as a concurrent request for the same
// record can.
type racedStore struct {
	*store.Memory
	collection string
}

func (s racedStore) Delete(ctx context.Context, collection, key string) (bool, error) {
	if collection == s.collection {
		_, _ = s.Memory.Delete(ctx, collection, key)
	}
	return s.Memory.Delete(ctx, collection, key)
}

func TestOnlyOneSubmissionOfAConsentFormActs(t *testing.T) {
	t.Parallel()
	f := consentFixture(t, func(o *oauth.ProxyOptions) { o.Store = racedStore{store.NewMemory(), "mcp-consent-csrf-tokens"} })
	b := newBrowser(f)
	rec := b.submit(b.render(b.start(f.registerClient())), "approve")
	if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
		t.Errorf("submit = %d %q, want 400", rec.Code, rec.Header().Get("Location"))
	}
}

// Of two callbacks for one transaction, only the one that consumes it
// issues a code.
func TestOnlyOneCallbackForATransactionIssuesACode(t *testing.T) {
	t.Parallel()
	f := consentFixture(t, func(o *oauth.ProxyOptions) { o.Store = racedStore{store.NewMemory(), "mcp-oauth-transactions"} })
	b := newBrowser(f)
	rec := b.do(http.MethodGet, f.callbackFor(b.approve(f.registerClient())), nil)
	if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
		t.Errorf("callback = %d %q, want 400", rec.Code, rec.Header().Get("Location"))
	}
}
