package oauth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store"
)

// armedStore is a memory store that, once armed, fails one operation on
// one collection, as a store whose server goes down mid-flow does.
type armedStore struct {
	*store.Memory
	mu             sync.Mutex
	op, collection string
}

func (s *armedStore) arm(op, collection string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.op, s.collection = op, collection
}

func (s *armedStore) fails(op, collection string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.op == op && collection == s.collection
}

func (s *armedStore) Get(ctx context.Context, collection, key string) (json.RawMessage, bool, error) {
	if s.fails("get", collection) {
		return nil, false, errStore
	}
	return s.Memory.Get(ctx, collection, key)
}

func (s *armedStore) Put(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) error {
	if s.fails("put", collection) {
		return errStore
	}
	return s.Memory.Put(ctx, collection, key, value, ttl)
}

func (s *armedStore) PutIfAbsent(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) (bool, error) {
	if s.fails("put", collection) {
		return false, errStore
	}
	return s.Memory.PutIfAbsent(ctx, collection, key, value, ttl)
}

func (s *armedStore) Delete(ctx context.Context, collection, key string) (bool, error) {
	if s.fails("delete", collection) {
		return false, errStore
	}
	return s.Memory.Delete(ctx, collection, key)
}

// failureFixture is a proxy over an armedStore, whose registrations
// expire, so that using one renews it.
func failureFixture(t *testing.T) (*proxyFixture, *armedStore) {
	t.Helper()
	s := &armedStore{Memory: store.NewMemory()}
	f := newProxyFixture(t, func(o *oauth.ProxyOptions) {
		o.Store = s
		o.ClientRegistrationTTL = time.Hour
	})
	return f, s
}

// The steps a store failure can interrupt. Each sets up what it needs,
// arms the store, runs the step, and reports whether the step failed as
// a server error.
var (
	authorizeStep = func(f *proxyFixture, arm func()) bool {
		clientID := f.registerClient()
		arm()
		rec := f.do(http.MethodGet, proxyAuthorizeQuery(clientID), nil)
		// Without patterns the error is answered, not redirected.
		return rec.Code == http.StatusInternalServerError || strings.Contains(rec.Body.String(), "server_error")
	}
	callbackStep = func(f *proxyFixture, arm func()) bool {
		callback := f.callbackFor(f.upstreamRedirect(f.registerClient()))
		arm()
		return f.do(http.MethodGet, callback, nil).Code == http.StatusInternalServerError
	}
	exchangeStep = func(f *proxyFixture, arm func()) bool {
		clientID := f.registerClient()
		code := f.code(clientID)
		arm()
		return f.exchange(clientID, code).status == http.StatusInternalServerError
	}
	refreshStep = func(f *proxyFixture, arm func()) bool {
		clientID, tokens := f.login()
		arm()
		return f.refresh(clientID, tokens.RefreshToken).status == http.StatusInternalServerError
	}
	reuseStep = func(f *proxyFixture, arm func()) bool {
		clientID, tokens := f.login()
		f.refresh(clientID, tokens.RefreshToken)
		f.clock.advance(time.Hour)
		arm()
		return f.refresh(clientID, tokens.RefreshToken).status == http.StatusInternalServerError
	}
	verifyStep = func(f *proxyFixture, arm func()) bool {
		_, tokens := f.login()
		arm()
		got := f.verify(tokens.AccessToken)
		return strings.Contains(got, errStore.Error())
	}
	revokeStep = func(which func(proxyTokens) string) func(f *proxyFixture, arm func()) bool {
		return func(f *proxyFixture, arm func()) bool {
			clientID, tokens := f.login()
			arm()
			rec := f.do(http.MethodPost, "/revoke", url.Values{"client_id": {clientID}, "token": {which(tokens)}})
			return rec.Code == http.StatusInternalServerError || strings.Contains(rec.Body.String(), "server_error")
		}
	}
	accessToken  = func(t proxyTokens) string { return t.AccessToken }
	refreshToken = func(t proxyTokens) string { return t.RefreshToken }
)

func TestProxyReportsStoreFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, op, collection string
		step                 func(f *proxyFixture, arm func()) bool
	}{
		{"registration stores the client", "put", "mcp-oauth-proxy-clients", func(f *proxyFixture, arm func()) bool {
			arm()
			rec := f.do(http.MethodPost, "/register", `{"redirect_uris": ["`+testRedirect+`"]}`)
			return rec.Code == http.StatusInternalServerError || strings.Contains(rec.Body.String(), "server_error")
		}},
		{"authorize reads the client", "get", "mcp-oauth-proxy-clients", authorizeStep},
		{"authorize stores the transaction", "put", "mcp-oauth-transactions", authorizeStep},
		{"callback reads the transaction", "get", "mcp-oauth-transactions", callbackStep},
		{"callback stores the code", "put", "mcp-authorization-codes", callbackStep},
		{"callback deletes the transaction", "delete", "mcp-oauth-transactions", callbackStep},
		{"exchange reads the code", "get", "mcp-authorization-codes", exchangeStep},
		{"exchange deletes the code", "delete", "mcp-authorization-codes", exchangeStep},
		{"exchange stores the upstream tokens", "put", "mcp-upstream-tokens", exchangeStep},
		{"exchange stores the jti", "put", "mcp-jti-mappings", exchangeStep},
		{"exchange stores the refresh token", "put", "mcp-refresh-tokens", exchangeStep},
		{"exchange renews the registration", "put", "mcp-oauth-proxy-clients", exchangeStep},
		{"refresh reads the refresh token", "get", "mcp-refresh-tokens", refreshStep},
		{"refresh reads the jti", "get", "mcp-jti-mappings", refreshStep},
		{"refresh reads the upstream tokens", "get", "mcp-upstream-tokens", refreshStep},
		{"refresh stores the upstream tokens", "put", "mcp-upstream-tokens", refreshStep},
		{"refresh checks the grant", "get", "mcp-ended-grants", refreshStep},
		{"refresh uses up the refresh token", "delete", "mcp-refresh-tokens", refreshStep},
		{"refresh stores the new jti", "put", "mcp-jti-mappings", refreshStep},
		{"refresh deletes the old jti", "delete", "mcp-jti-mappings", refreshStep},
		{"refresh records the rotation", "put", "mcp-rotated-refresh-tokens", refreshStep},
		{"reuse reads the rotation", "get", "mcp-rotated-refresh-tokens", reuseStep},
		{"reuse reads the upstream tokens", "get", "mcp-upstream-tokens", reuseStep},
		{"reuse ends the grant", "put", "mcp-ended-grants", reuseStep},
		{"reuse deletes the upstream tokens", "delete", "mcp-upstream-tokens", reuseStep},
		{"reuse deletes the rotation", "delete", "mcp-rotated-refresh-tokens", reuseStep},
		{"verify reads the jti", "get", "mcp-jti-mappings", verifyStep},
		{"verify reads the upstream tokens", "get", "mcp-upstream-tokens", verifyStep},
		{"verify checks the grant", "get", "mcp-ended-grants", verifyStep},
		{"revoking an access token deletes its jti", "delete", "mcp-jti-mappings", revokeStep(accessToken)},
		{"revoking a refresh token reads the upstream tokens", "get", "mcp-upstream-tokens", revokeStep(refreshToken)},
		{"revoking a refresh token ends the grant", "put", "mcp-ended-grants", revokeStep(refreshToken)},
		{"revoking a refresh token deletes its jti", "delete", "mcp-jti-mappings", revokeStep(refreshToken)},
		{"revoking a refresh token deletes its record", "delete", "mcp-refresh-tokens", revokeStep(refreshToken)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, s := failureFixture(t)
			if !c.step(f, func() { s.arm(c.op, c.collection) }) {
				t.Errorf("a failed %s on %s was not a server error", c.op, c.collection)
			}
		})
	}
}
