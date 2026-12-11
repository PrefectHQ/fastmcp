package auth

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// The client authentication methods an [IntrospectionTokenVerifier] uses
// with the introspection endpoint, from RFC 6749.
const (
	// ClientSecretBasic sends the client ID and secret in an HTTP Basic
	// Authorization header.
	ClientSecretBasic = "client_secret_basic"
	// ClientSecretPost sends them in the form body.
	ClientSecretPost = "client_secret_post"
)

// maxIntrospectionSize caps an introspection response, as a guard against
// a misbehaving endpoint.
const maxIntrospectionSize = 1 << 20

// IntrospectionOptions configure an [IntrospectionTokenVerifier].
type IntrospectionOptions struct {
	// IntrospectionURL is the RFC 7662 endpoint that verifies tokens.
	IntrospectionURL string
	// ClientID and ClientSecret authenticate this server to the endpoint.
	ClientID     string
	ClientSecret string
	// ClientAuthMethod is how the credentials are sent: [ClientSecretBasic],
	// the default, or [ClientSecretPost].
	ClientAuthMethod string
	// Timeout limits each introspection request. The default is 10 seconds.
	Timeout time.Duration
	// RequiredScopes are the scopes every token must grant.
	RequiredScopes []string
	// Audience lists the audiences of which a token's aud must name at
	// least one. Empty leaves the audience to the authorization server.
	Audience []string
	// BaseURL is the server's public URL.
	BaseURL string
	// CacheTTL is how long a successful verification is reused without
	// asking the endpoint again, never past the token's expiry. Zero, the
	// default, asks on every request, so a revoked token stops working at
	// once.
	CacheTTL time.Duration
	// MaxCacheSize caps the cached verifications. Zero means 10,000.
	MaxCacheSize int
	// HTTPClient sends the requests in place of a client with Timeout.
	HTTPClient *http.Client
}

// An IntrospectionTokenVerifier verifies opaque tokens with an RFC 7662
// token introspection endpoint, with the rules of Python FastMCP's
// IntrospectionTokenVerifier: the response must be 200 with active the
// JSON boolean true, exp must not have passed, and the audience and
// required scopes must match when they are configured. Python reads any
// active it finds true, such as the string "false", as active; RFC 7662
// makes active a boolean, so Go accepts only true. Every failure, an
// endpoint that cannot be reached included, refuses the token, as in
// Python.
type IntrospectionTokenVerifier struct {
	fastmcp.BaseAuthProvider
	opts   IntrospectionOptions
	client *http.Client
	cache  *tokenCache
}

// NewIntrospectionTokenVerifier returns a verifier for opts, or an error
// when the endpoint URL is missing, the client authentication method is
// unknown, an audience is empty, or a duration or the cache size is
// negative.
func NewIntrospectionTokenVerifier(opts IntrospectionOptions) (*IntrospectionTokenVerifier, error) {
	if opts.ClientAuthMethod == "" {
		opts.ClientAuthMethod = ClientSecretBasic
	}
	switch {
	case opts.IntrospectionURL == "":
		return nil, errors.New("auth: an IntrospectionTokenVerifier needs an IntrospectionURL")
	case opts.ClientAuthMethod != ClientSecretBasic && opts.ClientAuthMethod != ClientSecretPost:
		return nil, fmt.Errorf("auth: invalid ClientAuthMethod %q; must be %q or %q", opts.ClientAuthMethod, ClientSecretBasic, ClientSecretPost)
	case slices.Contains(opts.Audience, ""):
		return nil, errors.New("auth: Audience must contain nonempty strings")
	case opts.Timeout < 0 || opts.CacheTTL < 0 || opts.MaxCacheSize < 0:
		return nil, errors.New("auth: Timeout, CacheTTL, and MaxCacheSize must not be negative")
	}
	if opts.Timeout == 0 {
		opts.Timeout = 10 * time.Second
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{
			Transport:     ownTransport(),
			Timeout:       opts.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return &IntrospectionTokenVerifier{
		BaseAuthProvider: fastmcp.BaseAuthProvider{BaseURL: opts.BaseURL, Scopes: opts.RequiredScopes},
		opts:             opts,
		client:           client,
		cache:            newTokenCache(opts.CacheTTL, opts.MaxCacheSize),
	}, nil
}

// VerifyToken asks the introspection endpoint about token. Every refusal
// wraps [fastmcp.ErrInvalidToken].
func (v *IntrospectionTokenVerifier) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	if cached, ok := v.cache.get(token); ok {
		return cached, nil
	}
	data, err := v.introspect(ctx, token)
	if err != nil {
		return nil, invalid("introspection failed: %v", err)
	}
	result, err := v.check(data, token)
	if err != nil {
		return nil, err
	}
	v.cache.set(token, result)
	return result, nil
}

// introspect posts token to the endpoint and returns the JSON object it
// answers with.
func (v *IntrospectionTokenVerifier) introspect(ctx context.Context, token string) (map[string]any, error) {
	body := "token=" + url.QueryEscape(token) + "&token_type_hint=access_token"
	if v.opts.ClientAuthMethod == ClientSecretPost {
		body += "&client_id=" + url.QueryEscape(v.opts.ClientID) + "&client_secret=" + url.QueryEscape(v.opts.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.opts.IntrospectionURL, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if v.opts.ClientAuthMethod == ClientSecretBasic {
		// Python joins the credentials as they are, without the form
		// encoding RFC 6749 section 2.3.1 asks for, so a secret with a
		// colon or a percent sign reaches the endpoint the same way.
		credentials := base64.StdEncoding.EncodeToString([]byte(v.opts.ClientID + ":" + v.opts.ClientSecret))
		req.Header.Set("Authorization", "Basic "+credentials)
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxIntrospectionSize+1))
	if err == nil && len(raw) > maxIntrospectionSize {
		err = errors.New("the response is too large")
	}
	if err != nil {
		return nil, err
	}
	var data map[string]any
	if err := decodeJSON(raw, &data); err != nil || data == nil {
		return nil, errors.New("the response is not a JSON object")
	}
	return data, nil
}

// check applies Python's rules to an introspection response, in Python's
// order.
func (v *IntrospectionTokenVerifier) check(data map[string]any, token string) (*fastmcp.VerifiedToken, error) {
	// RFC 7662 makes active a boolean. Python reads any truthy value, such
	// as the string "false", as active; Go reads only true.
	if active, _ := data["active"].(bool); !active {
		return nil, invalid("the token is not active")
	}
	client, err := introspectedClientID(data)
	if err != nil {
		return nil, err
	}
	exp, hasExp := data["exp"]
	if pythonTruthy(exp) {
		n, ok := number(exp)
		if !ok || n < float64(time.Now().UnixNano())/1e9 {
			return nil, invalid("the token has expired")
		}
	}
	var expiresAt time.Time
	if hasExp && exp != nil {
		// Python stores int(exp), which refuses what is not a number, and
		// reads a zero as no expiry.
		n, ok := number(exp)
		if !ok {
			return nil, invalid("the token's exp is not a number")
		}
		if math.Trunc(n) != 0 {
			expiresAt = unixTime(n)
		}
	}
	if len(v.opts.Audience) > 0 && !introspectedAudience(data["aud"], v.opts.Audience) {
		return nil, invalid("the audience %v is not accepted", data["aud"])
	}
	scopes, err := introspectedScopes(data["scope"])
	if err != nil {
		return nil, err
	}
	for _, scope := range v.Scopes {
		if !slices.Contains(scopes, scope) {
			return nil, invalid("the token lacks the required scope %q", scope)
		}
	}
	subject, ok := data["sub"].(string)
	if data["sub"] != nil && !ok {
		return nil, invalid("the token's sub is not a string")
	}
	return &fastmcp.VerifiedToken{
		Token:     token,
		ClientID:  client,
		Scopes:    scopes,
		ExpiresAt: expiresAt,
		Subject:   subject,
		Claims:    data,
	}, nil
}

// introspectedClientID returns client_id when Python counts it as true,
// and otherwise sub as Python's str writes it, even when sub is null, or
// "unknown" when there is no sub.
func introspectedClientID(data map[string]any) (string, error) {
	value := data["client_id"]
	if !pythonTruthy(value) {
		sub, present := data["sub"]
		if !present {
			return "unknown", nil
		}
		value = sub
	}
	s, err := pythonText(value)
	if err != nil {
		return "", invalid("the token's client ID is a %s", err)
	}
	return s, nil
}

// introspectedAudience reports whether aud, a nonempty string or a
// nonempty list of nonempty strings, names one of the accepted audiences.
func introspectedAudience(aud any, accepted []string) bool {
	var audiences []any
	switch a := aud.(type) {
	case string:
		audiences = []any{a}
	case []any:
		audiences = a
	}
	if len(audiences) == 0 || slices.ContainsFunc(audiences, func(item any) bool { s, ok := item.(string); return !ok || s == "" }) {
		return false
	}
	return slices.ContainsFunc(accepted, func(want string) bool { return slices.Contains(audiences, any(want)) })
}

// introspectedScopes reads scope as Python does: a string split on
// whitespace, or a list whose items Python counts as true, each written
// as Python's str writes it. Any other value grants no scope.
func introspectedScopes(scope any) ([]string, error) {
	switch v := scope.(type) {
	case string:
		return pythonFields(v), nil
	case []any:
		scopes := []string{}
		for _, item := range v {
			s, ok, err := pythonStr(item)
			if err != nil {
				return nil, invalid("a scope is a %s", err)
			}
			if ok {
				scopes = append(scopes, s)
			}
		}
		return scopes, nil
	}
	return []string{}, nil
}
