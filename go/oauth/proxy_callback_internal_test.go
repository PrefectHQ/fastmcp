package oauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/store"
)

// TestCallbackRedirectsOnlyWhereTheClientMay has the upstream provider
// answer a transaction with an error, or with a code. The proxy sends the
// browser on only to a redirect URI that the transaction's client may
// still use, and answers a store failure with 500.
func TestCallbackRedirectsOnlyWhereTheClientMay(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		param    string
		store    store.Store
		clientID string
		redirect string
		want     int
	}{
		{"a registered redirect URI", "error", store.NewMemory(), "client", "http://localhost:3000/cb", http.StatusFound},
		{"one the client did not register", "error", store.NewMemory(), "client", "https://evil.example/cb", http.StatusBadRequest},
		{"a code for a redirect URI the client did not register", "code", store.NewMemory(), "client", "https://evil.example/cb", http.StatusBadRequest},
		{"a client that is gone", "error", store.NewMemory(), "gone", "http://localhost:3000/cb", http.StatusBadRequest},
		{"another request ended the transaction", "error", racingStore{store.NewMemory(), collectionTransactions}, "client", "http://localhost:3000/cb", http.StatusBadRequest},
		{"the transaction cannot be deleted", "error", &deleteFails{Memory: store.NewMemory(), collection: collectionTransactions}, "client", "http://localhost:3000/cb", http.StatusInternalServerError},
		{"the client cannot be read", "error", &nthGetFails{Memory: store.NewMemory(), collection: collectionClients, n: 1}, "client", "http://localhost:3000/cb", http.StatusInternalServerError},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			p := newInternalProxy(t, nil, func(o *ProxyOptions) { o.Store = c.store })
			backend := &proxyBackend{p: p.Proxy}
			if err := backend.RegisterClient(ctx, &Client{ClientID: "client", RedirectURIs: []string{"http://localhost:3000/cb"}}); err != nil {
				t.Fatal(err)
			}
			txn := ProxyTransaction{TxnID: "txn", ClientID: c.clientID, ClientRedirectURI: c.redirect, ClientState: "s", Scopes: []string{}}
			if err := p.transactions.Put(ctx, "txn", txn, time.Minute); err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()

			p.callback(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/auth/callback?"+url.Values{"state": {"txn"}, c.param: {"access_denied"}}.Encode(), nil))

			if rec.Code != c.want {
				t.Errorf("got %d %s, want %d", rec.Code, rec.Header().Get("Location"), c.want)
			}
		})
	}
}

// deleteFails is a memory store whose deletes from a collection fail.
type deleteFails struct {
	*store.Memory
	collection string
}

func (s *deleteFails) Delete(ctx context.Context, collection, key string) (bool, error) {
	if collection == s.collection {
		return false, errVerifier
	}
	return s.Memory.Delete(ctx, collection, key)
}
