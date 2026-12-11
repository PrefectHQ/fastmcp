package fastmcp_test

import (
	"context"
	"errors"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// token returns a verified token that holds scopes.
func token(scopes ...string) *fastmcp.VerifiedToken {
	return &fastmcp.VerifiedToken{ClientID: "client", Scopes: scopes}
}

// tagged returns a tool with tags, as AddTool lists one.
func tagged(tags ...any) *mcp.Tool {
	return &mcp.Tool{Name: "t", Meta: mcp.Meta{"fastmcp": map[string]any{"tags": tags}}}
}

func allow(t *testing.T, check fastmcp.AuthCheck, a fastmcp.AuthContext) bool {
	t.Helper()
	ok, err := check.Allow(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestRequireScopes(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		required []string
		token    *fastmcp.VerifiedToken
		want     bool
	}{
		"the scope":        {[]string{"admin"}, token("admin"), true},
		"all of them":      {[]string{"read", "write"}, token("read", "write", "admin"), true},
		"another scope":    {[]string{"admin"}, token("read"), false},
		"some of them":     {[]string{"read", "write"}, token("read"), false},
		"no token":         {[]string{"admin"}, nil, false},
		"none, a token":    {nil, token(), true},
		"none, no token":   {nil, nil, false},
		"a nil scope list": {[]string{"admin"}, &fastmcp.VerifiedToken{}, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := allow(t, fastmcp.RequireScopes(c.required...), fastmcp.AuthContext{Token: c.token, Component: tagged()})
			if got != c.want {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestRestrictTag(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		component any
		token     *fastmcp.VerifiedToken
		want      bool
	}{
		"untagged, no token":     {tagged("other"), nil, true},
		"tagged, no token":       {tagged("admin"), nil, false},
		"tagged, another scope":  {tagged("admin"), token("read"), false},
		"tagged, the scope":      {tagged("admin"), token("admin"), true},
		"tags as strings":        {&mcp.Prompt{Meta: mcp.Meta{"fastmcp": map[string]any{"tags": []string{"admin"}}}}, nil, false},
		"a tag that is a number": {tagged(1, "other"), nil, true},
		"no meta":                {&mcp.Resource{}, nil, true},
		"not a component":        {"tool", nil, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := allow(t, fastmcp.RestrictTag("admin", "admin"), fastmcp.AuthContext{Token: c.token, Component: c.component})
			if got != c.want {
				t.Fatalf("got %v", got)
			}
		})
	}
}

// keycloakRoles reads Keycloak's roles.
func keycloakRoles(claims map[string]any) any {
	realm, _ := claims["realm_access"].(map[string]any)
	return realm["roles"]
}

func withClaims(claims map[string]any) *fastmcp.VerifiedToken {
	return &fastmcp.VerifiedToken{ClientID: "client", Claims: claims}
}

func TestRequireRoles(t *testing.T) {
	t.Parallel()
	keycloak := map[string]any{"realm_access": map[string]any{"roles": []any{"admin", "viewer"}}}
	cases := map[string]struct {
		roles   []string
		extract func(map[string]any) any
		token   *fastmcp.VerifiedToken
		want    bool
	}{
		"the role":                {[]string{"admin"}, keycloakRoles, withClaims(keycloak), true},
		"all of them":             {[]string{"admin", "viewer"}, keycloakRoles, withClaims(keycloak), true},
		"one is missing":          {[]string{"admin", "auditor"}, keycloakRoles, withClaims(keycloak), false},
		"no token":                {[]string{"admin"}, keycloakRoles, nil, false},
		"no claim":                {[]string{"admin"}, keycloakRoles, withClaims(map[string]any{}), false},
		"a malformed claim":       {[]string{"admin"}, keycloakRoles, withClaims(map[string]any{"realm_access": "admin"}), false},
		"an extract that panics":  {[]string{"admin"}, func(map[string]any) any { panic("no roles claim") }, withClaims(nil), false},
		"one role as a string":    {[]string{"admin"}, func(c map[string]any) any { return c["role"] }, withClaims(map[string]any{"role": "admin"}), true},
		"a string is not letters": {[]string{"a"}, func(c map[string]any) any { return c["role"] }, withClaims(map[string]any{"role": "admin"}), false},
		"a []string":              {[]string{"admin"}, func(map[string]any) any { return []string{"admin"} }, withClaims(nil), true},
		"a number":                {[]string{"admin"}, func(map[string]any) any { return 1 }, withClaims(nil), false},
		"non-strings in the list": {[]string{"admin"}, func(map[string]any) any { return []any{1, "admin"} }, withClaims(nil), true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := allow(t, fastmcp.RequireRoles(c.extract, c.roles...), fastmcp.AuthContext{Token: c.token, Component: tagged()})
			if got != c.want {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestRequireRolesPanicsWithoutRoles(t *testing.T) {
	t.Parallel()
	want := "fastmcp: RequireRoles needs at least one role; a check with no roles would allow any authenticated caller"
	if got := panicMessage(func() { fastmcp.RequireRoles(keycloakRoles) }); got != want {
		t.Fatalf("got %q", got)
	}
}

// verdict is a check that returns what it was built with.
func verdict(ok bool, err error) fastmcp.AuthCheck {
	return fastmcp.AuthCheckFunc(func(context.Context, fastmcp.AuthContext) (bool, error) { return ok, err })
}

// counted is a check that allows and counts its runs.
func counted(runs *int) fastmcp.AuthCheck {
	return fastmcp.AuthCheckFunc(func(context.Context, fastmcp.AuthContext) (bool, error) {
		*runs++
		return true, nil
	})
}

var panicking = fastmcp.AuthCheckFunc(func(context.Context, fastmcp.AuthContext) (bool, error) { panic("boom") })

func TestRunAuthChecks(t *testing.T) {
	t.Parallel()
	denial := &fastmcp.AuthorizationError{Message: "email not verified"}
	cases := map[string]struct {
		checks  []fastmcp.AuthCheck
		want    bool
		wantErr error
	}{
		"no checks":                      {nil, true, nil},
		"all allow":                      {[]fastmcp.AuthCheck{verdict(true, nil), verdict(true, nil)}, true, nil},
		"one denies":                     {[]fastmcp.AuthCheck{verdict(true, nil), verdict(false, nil)}, false, nil},
		"a denial with a message":        {[]fastmcp.AuthCheck{verdict(false, denial)}, false, denial},
		"a wrapped denial":               {[]fastmcp.AuthCheck{verdict(true, errors.Join(errors.New("x"), denial))}, false, denial},
		"another error denies quietly":   {[]fastmcp.AuthCheck{verdict(true, errors.New("database down"))}, false, nil},
		"a panic denies":                 {[]fastmcp.AuthCheck{panicking}, false, nil},
		"a denial stops before a panic":  {[]fastmcp.AuthCheck{verdict(false, denial), panicking}, false, denial},
		"a scope check and an allowance": {[]fastmcp.AuthCheck{fastmcp.RequireScopes("read"), verdict(true, nil)}, true, nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := fastmcp.RunAuthChecks(t.Context(), fastmcp.AuthContext{Token: token("read")}, c.checks...)
			if got != c.want || !errors.Is(err, c.wantErr) {
				t.Fatalf("got %v, %v", got, err)
			}
		})
	}
}

func TestRunAuthChecksStopsAtTheFirstDenial(t *testing.T) {
	t.Parallel()
	runs := 0

	_, _ = fastmcp.RunAuthChecks(t.Context(), fastmcp.AuthContext{}, verdict(false, nil), counted(&runs))

	if runs != 0 {
		t.Fatalf("the check after the denial ran %d times", runs)
	}
}

func TestInsufficientScopeErrorIsAnAuthorizationError(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		err  *fastmcp.InsufficientScopeError
		want string
	}{
		"default message": {&fastmcp.InsufficientScopeError{RequiredScopes: []string{"read", "write"}}, "Insufficient scope. Required: read, write"},
		"no scopes":       {&fastmcp.InsufficientScopeError{}, "Insufficient scope. Required: (unknown)"},
		"own message":     {&fastmcp.InsufficientScopeError{RequiredScopes: []string{"read"}, Message: "ask for read"}, "ask for read"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			authErr, ok := errors.AsType[*fastmcp.AuthorizationError](c.err)
			if c.err.Error() != c.want || !ok || authErr.Error() != c.want {
				t.Fatalf("got %q, %v", c.err.Error(), authErr)
			}
		})
	}
}
