package oauth_test

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/prefectlabs/fastmcp-go/oauth"
)

func TestAClientWithoutGrantTypesGetsTheDefaults(t *testing.T) {
	t.Parallel()
	backend := newScriptedBackend()
	backend.getClient = func(context.Context, string) (*oauth.Client, error) {
		return &oauth.Client{ClientID: "client-1", TokenEndpointAuthMethod: "none"}, nil
	}
	s := newTestServer(t, backend, oauth.Options{})
	rec := s.do(http.MethodPost, "/token", url.Values{"grant_type": {"refresh_token"}, "client_id": {"client-1"}, "refresh_token": {"r"}})
	if code, _ := errorOf(t, rec); code != "invalid_grant" {
		t.Errorf("%s, want invalid_grant", code)
	}
}

func TestRevokeARefreshTokenByHint(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		owner   string
		revoked bool
	}{
		{"own token", "client-1", true},
		{"another client's token", "client-2", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			backend := newScriptedBackend()
			registeredClient(t, backend)
			backend.loadRefresh = func(context.Context, *oauth.Client, string) (*oauth.RefreshToken, error) {
				return &oauth.RefreshToken{Token: "r", ClientID: c.owner}, nil
			}
			revoked := false
			backend.revokeRefresh = func(context.Context, *oauth.RefreshToken) error { revoked = true; return nil }
			s := newTestServer(t, backend, oauth.Options{Revocation: true})
			rec := s.do(http.MethodPost, "/revoke", url.Values{"client_id": {"client-1"}, "client_secret": {""}, "token": {"r"}, "token_type_hint": {"refresh_token"}})
			if rec.Code != http.StatusOK || revoked != c.revoked {
				t.Errorf("%d, revoked %v, want %v", rec.Code, revoked, c.revoked)
			}
		})
	}
}
