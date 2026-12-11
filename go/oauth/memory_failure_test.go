package oauth_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store"
)

var errStore = errors.New("store unavailable")

// failingStore is a memory store that fails one operation on one
// collection, as a store whose server is down does.
type failingStore struct {
	*store.Memory
	op, collection string
}

func (s failingStore) fails(op, collection string) bool {
	return s.op == op && strings.HasSuffix(collection, s.collection)
}

func (s failingStore) Get(ctx context.Context, collection, key string) (json.RawMessage, bool, error) {
	if s.fails("get", collection) {
		return nil, false, errStore
	}
	return s.Memory.Get(ctx, collection, key)
}

func (s failingStore) Put(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) error {
	if s.fails("put", collection) {
		return errStore
	}
	return s.Memory.Put(ctx, collection, key, value, ttl)
}

func (s failingStore) Delete(ctx context.Context, collection, key string) (bool, error) {
	if s.fails("delete", collection) {
		return false, errStore
	}
	return s.Memory.Delete(ctx, collection, key)
}

// backendFlow runs one backend operation after the setup that reaches it.
type backendFlow func(ctx context.Context, b *oauth.StoreBackend, client *oauth.Client, tokens *oauth.Token) error

func TestStoreBackendReportsStoreFailures(t *testing.T) {
	t.Parallel()
	refreshOf := func(_ context.Context, _ *oauth.StoreBackend, client *oauth.Client, tokens *oauth.Token) *oauth.RefreshToken {
		return &oauth.RefreshToken{Token: tokens.RefreshToken, ClientID: client.ClientID, Scopes: []string{"read"}}
	}
	// redeem authorizes client and redeems the code it gets, which it
	// returns.
	redeem := func(ctx context.Context, b *oauth.StoreBackend, c *oauth.Client) (string, error) {
		location, _ := b.Authorize(ctx, c, oauth.AuthorizationParams{RedirectURI: testRedirect})
		u, _ := url.Parse(location)
		code, err := b.LoadAuthorizationCode(ctx, c, u.Query().Get("code"))
		if err != nil {
			return "", err
		}
		_, err = b.ExchangeAuthorizationCode(ctx, c, code)
		return code.Code, err
	}
	cases := []struct {
		name, op, collection string
		run                  backendFlow
	}{
		{"authorize reads the client", "get", "clients", func(ctx context.Context, b *oauth.StoreBackend, c *oauth.Client, _ *oauth.Token) error {
			_, err := b.Authorize(ctx, c, oauth.AuthorizationParams{RedirectURI: testRedirect})
			return err
		}},
		{"authorize stores the code", "put", "authorization-codes", func(ctx context.Context, b *oauth.StoreBackend, c *oauth.Client, _ *oauth.Token) error {
			_, err := b.Authorize(ctx, c, oauth.AuthorizationParams{RedirectURI: testRedirect})
			return err
		}},
		{"exchange consumes the code", "delete", "authorization-codes", func(ctx context.Context, b *oauth.StoreBackend, c *oauth.Client, _ *oauth.Token) error {
			_, err := b.ExchangeAuthorizationCode(ctx, c, &oauth.AuthorizationCode{Code: "c"})
			return err
		}},
		{"loading a code reads it", "get", "authorization-codes", func(ctx context.Context, b *oauth.StoreBackend, c *oauth.Client, _ *oauth.Token) error {
			_, err := b.LoadAuthorizationCode(ctx, c, "c")
			return err
		}},
		{"loading an unknown code checks whether it was spent", "get", "spent-tokens", func(ctx context.Context, b *oauth.StoreBackend, c *oauth.Client, _ *oauth.Token) error {
			_, err := b.LoadAuthorizationCode(ctx, c, "c")
			return err
		}},
		{"exchange issues the tokens", "put", "access-tokens", func(ctx context.Context, b *oauth.StoreBackend, c *oauth.Client, _ *oauth.Token) error {
			_, err := redeem(ctx, b, c)
			return err
		}},
		{"exchange remembers the spent code", "put", "spent-tokens", func(ctx context.Context, b *oauth.StoreBackend, c *oauth.Client, _ *oauth.Token) error {
			_, err := redeem(ctx, b, c)
			return err
		}},
		{"a replayed code revokes its tokens", "delete", "access-tokens", func(ctx context.Context, b *oauth.StoreBackend, c *oauth.Client, _ *oauth.Token) error {
			code, _ := redeem(ctx, b, c)
			_, err := b.LoadAuthorizationCode(ctx, c, code)
			return err
		}},
		{"a replayed code forgets its spent record", "delete", "spent-tokens", func(ctx context.Context, b *oauth.StoreBackend, c *oauth.Client, _ *oauth.Token) error {
			code, _ := redeem(ctx, b, c)
			_, err := b.LoadAuthorizationCode(ctx, c, code)
			return err
		}},
		{"loading a refresh token reads it", "get", "refresh-tokens", func(ctx context.Context, b *oauth.StoreBackend, c *oauth.Client, tokens *oauth.Token) error {
			_, err := b.LoadRefreshToken(ctx, c, tokens.RefreshToken)
			return err
		}},
		{"issue stores the access token", "put", "access-tokens", func(ctx context.Context, b *oauth.StoreBackend, c *oauth.Client, tokens *oauth.Token) error {
			_, err := b.ExchangeRefreshToken(ctx, c, refreshOf(ctx, b, c, tokens), []string{"read"})
			return err
		}},
		{"issue stores the refresh token", "put", "refresh-tokens", func(ctx context.Context, b *oauth.StoreBackend, c *oauth.Client, tokens *oauth.Token) error {
			_, err := b.ExchangeRefreshToken(ctx, c, refreshOf(ctx, b, c, tokens), []string{"read"})
			return err
		}},
		{"rotation reads the refresh token", "get", "refresh-tokens", func(ctx context.Context, b *oauth.StoreBackend, c *oauth.Client, tokens *oauth.Token) error {
			_, err := b.ExchangeRefreshToken(ctx, c, refreshOf(ctx, b, c, tokens), nil)
			return err
		}},
		{"rotation deletes the refresh token", "delete", "refresh-tokens", func(ctx context.Context, b *oauth.StoreBackend, c *oauth.Client, tokens *oauth.Token) error {
			_, err := b.ExchangeRefreshToken(ctx, c, refreshOf(ctx, b, c, tokens), nil)
			return err
		}},
		{"rotation deletes the access token", "delete", "access-tokens", func(ctx context.Context, b *oauth.StoreBackend, c *oauth.Client, tokens *oauth.Token) error {
			_, err := b.ExchangeRefreshToken(ctx, c, refreshOf(ctx, b, c, tokens), nil)
			return err
		}},
		{"revoking an access token reads it", "get", "access-tokens", func(ctx context.Context, b *oauth.StoreBackend, _ *oauth.Client, tokens *oauth.Token) error {
			return b.RevokeAccessToken(ctx, &fastmcp.VerifiedToken{Token: tokens.AccessToken})
		}},
		{"revoking a refresh token reads it", "get", "refresh-tokens", func(ctx context.Context, b *oauth.StoreBackend, c *oauth.Client, tokens *oauth.Token) error {
			return b.RevokeRefreshToken(ctx, refreshOf(ctx, b, c, tokens))
		}},
		{"revoking deletes the refresh token", "delete", "refresh-tokens", func(ctx context.Context, b *oauth.StoreBackend, _ *oauth.Client, tokens *oauth.Token) error {
			return b.RevokeAccessToken(ctx, &fastmcp.VerifiedToken{Token: tokens.AccessToken})
		}},
		{"revoking deletes the access token", "delete", "access-tokens", func(ctx context.Context, b *oauth.StoreBackend, _ *oauth.Client, tokens *oauth.Token) error {
			return b.RevokeAccessToken(ctx, &fastmcp.VerifiedToken{Token: tokens.AccessToken})
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fs := &failingStore{Memory: store.NewMemory()}
			backend := oauth.NewStoreBackend(fs, oauth.StoreBackendOptions{})
			client := registeredClient(t, backend)
			tokens := exampleTokens(backend, client)
			fs.op, fs.collection = c.op, c.collection
			if err := c.run(context.Background(), backend, client, tokens); !errors.Is(err, errStore) {
				t.Errorf("error = %v, want the store's", err)
			}
		})
	}
}

// recordingStore is a memory store that keeps every value written to it.
type recordingStore struct {
	*store.Memory
	mu      sync.Mutex
	written []string
}

func (s *recordingStore) Put(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) error {
	s.mu.Lock()
	s.written = append(s.written, string(value))
	s.mu.Unlock()
	return s.Memory.Put(ctx, collection, key, value, ttl)
}

func TestStoreBackendNeverStoresAUsableCredential(t *testing.T) {
	t.Parallel()
	rs := &recordingStore{Memory: store.NewMemory()}
	backend := oauth.NewStoreBackend(rs, oauth.StoreBackendOptions{})
	client := registeredClient(t, backend)
	ctx := context.Background()
	location, _ := backend.Authorize(ctx, client, oauth.AuthorizationParams{RedirectURI: testRedirect, Scopes: []string{"read"}})
	u, _ := url.Parse(location)
	code, _ := backend.LoadAuthorizationCode(ctx, client, u.Query().Get("code"))
	tokens, _ := backend.ExchangeAuthorizationCode(ctx, client, code)
	refresh, _ := backend.LoadRefreshToken(ctx, client, tokens.RefreshToken)
	rotated, _ := backend.ExchangeRefreshToken(ctx, client, refresh, nil)
	access, _ := backend.LoadAccessToken(ctx, rotated.AccessToken)
	credentials := []string{code.Code, tokens.AccessToken, tokens.RefreshToken, rotated.AccessToken, rotated.RefreshToken}
	for _, value := range rs.written {
		for _, credential := range credentials {
			if strings.Contains(value, credential) {
				t.Errorf("the store holds %q in %s", credential, value)
			}
		}
	}
	if access.Token != rotated.AccessToken || refresh.Token != tokens.RefreshToken {
		t.Errorf("loaded %q and %q, want the presented credentials", access.Token, refresh.Token)
	}
}
