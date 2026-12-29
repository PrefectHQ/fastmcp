package providers

import (
	"context"
	"encoding/base64"
	"slices"
	"testing"
	"time"
)

// azureTestScopes are Python's test provider's scopes: client ID
// test-client, required read and write.
func azureTestScopes(additional ...string) azureScopes {
	return azureScopes{identifierURI: "api://test-client", required: []string{"read", "write"}, additional: append(additional, "offline_access")}
}

func TestAzureScopesPrefix(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		scopes []string
		want   []string
	}{
		{"short form", []string{"read", "write"}, []string{"api://test-client/read", "api://test-client/write"}},
		{"OIDC scopes stay", []string{"openid", "profile", "email", "offline_access"}, []string{"openid", "profile", "email", "offline_access"}},
		{"mixed", []string{"openid", "read"}, []string{"openid", "api://test-client/read"}},
		{"dot notation is prefixed", []string{"User.Read"}, []string{"api://test-client/User.Read"}},
		{"full URI stays", []string{"https://graph.microsoft.com/User.Read"}, []string{"https://graph.microsoft.com/User.Read"}},
		{"already prefixed stays", []string{"api://test-client/read"}, []string{"api://test-client/read"}},
		{"a path stays", []string{"other/read"}, []string{"other/read"}},
		{"none", []string{}, []string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := azureTestScopes().prefix(c.scopes); !slices.Equal(got, c.want) {
				t.Errorf("prefix = %v, want %v", got, c.want)
			}
		})
	}
}

func TestAzureScopesForTokenExchange(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		additional []string
		scopes     []string
		want       []string
	}{
		{"prefixed with offline_access", nil, []string{"read", "write"}, []string{"api://test-client/read", "api://test-client/write", "offline_access"}},
		{"no scopes falls back to required", nil, nil, []string{"api://test-client/read", "api://test-client/write", "offline_access"}},
		{"additional OIDC scopes", []string{"openid", "profile"}, []string{"read"}, []string{"api://test-client/read", "openid", "profile", "offline_access"}},
		{"other APIs excluded", []string{"User.Read", "https://graph.microsoft.com/Mail.Read"}, []string{"read"}, []string{"api://test-client/read", "offline_access"}},
		{"repeats dropped", []string{"openid"}, []string{"read", "openid", "read"}, []string{"api://test-client/read", "openid", "offline_access"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := azureTestScopes(c.additional...).forTokenExchange(c.scopes); !slices.Equal(got, c.want) {
				t.Errorf("forTokenExchange = %v, want %v", got, c.want)
			}
		})
	}
}

func TestAzureScopesForRefresh(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		additional []string
		scopes     []string
		want       []string
	}{
		{"basic prefixing", nil, []string{"read", "write"}, []string{"api://test-client/read", "api://test-client/write", "offline_access"}},
		{"already prefixed", nil, []string{"api://test-client/read"}, []string{"api://test-client/read", "offline_access"}},
		{"with additional scopes", []string{"User.Read", "openid"}, []string{"read"}, []string{"api://test-client/read", "openid", "offline_access"}},
		{"stored additional scopes dropped", []string{"User.Read"}, []string{"read", "User.Read"}, []string{"api://test-client/read", "offline_access"}},
		{"mixed", nil, []string{"read", "api://test-client/write", "openid"}, []string{"api://test-client/read", "api://test-client/write", "openid", "offline_access"}},
		{"scope with a slash", nil, []string{"https://graph.microsoft.com/User.Read"}, []string{"https://graph.microsoft.com/User.Read", "offline_access"}},
		{"empty falls back to required", nil, []string{}, []string{"api://test-client/read", "api://test-client/write", "offline_access"}},
		{"repeats dropped", nil, []string{"read", "read"}, []string{"api://test-client/read", "offline_access"}},
		{"prefixed variants dropped", nil, []string{"read", "api://test-client/read"}, []string{"api://test-client/read", "offline_access"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := azureTestScopes(c.additional...).forRefresh(c.scopes); !slices.Equal(got, c.want) {
				t.Errorf("forRefresh = %v, want %v", got, c.want)
			}
		})
	}
}

func TestAzureScopesFromIDPIsTheInverseOfPrefix(t *testing.T) {
	t.Parallel()
	s := azureTestScopes()
	scopes := []string{"read", "openid", "https://graph.microsoft.com/User.Read", "offline_access"}
	if got := s.fromIDP(s.prefix(scopes)); !slices.Equal(got, scopes) {
		t.Errorf("fromIDP(prefix) = %v", got)
	}
}

// azureJWT is an unsigned JWT with payload as its claims.
func azureJWT(payload string) string {
	return "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".sig"
}

func TestAzureClaims(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		tokens map[string]any
		want   map[string]any
	}{
		{"identity claims", map[string]any{"access_token": azureJWT(`{"oid": "o-1", "tid": "t-1", "roles": ["admin"], "scp": "read", "aud": "x"}`)}, map[string]any{"oid": "o-1", "tid": "t-1", "roles": []any{"admin"}}},
		{"no access token", map[string]any{}, nil},
		{"not a string", map[string]any{"access_token": 42}, nil},
		{"not a JWT", map[string]any{"access_token": "opaque"}, nil},
		{"payload not base64", map[string]any{"access_token": "a.!!!.c"}, nil},
		{"payload not JSON", map[string]any{"access_token": "a." + base64.RawURLEncoding.EncodeToString([]byte("[1")) + ".c"}, nil},
		{"payload not an object", map[string]any{"access_token": azureJWT(`[1, 2]`)}, nil},
		{"no identity claims", map[string]any{"access_token": azureJWT(`{"scp": "read"}`)}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := azureClaims(context.Background(), c.tokens)
			if err != nil || len(got) != len(c.want) || got["oid"] != c.want["oid"] || got["tid"] != c.want["tid"] {
				t.Errorf("azureClaims = %v, %v, want %v", got, err, c.want)
			}
		})
	}
}

func TestAzureLifetime(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		value any
		want  time.Duration
	}{
		{"seconds", float64(3599), 3599 * time.Second},
		{"string", "3599", 3599 * time.Second},
		{"capped", float64(1e30), 24 * time.Hour},
		{"negative", float64(-5), 0},
		{"zero", float64(0), 0},
		{"missing", nil, 0},
		{"unreadable", "soon", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := azureLifetime(c.value); got != c.want {
				t.Errorf("azureLifetime(%v) = %v, want %v", c.value, got, c.want)
			}
		})
	}
}
