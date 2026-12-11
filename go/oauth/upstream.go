package oauth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// The ways an [Proxy] authenticates to the upstream token endpoint
// (RFC 6749 section 2.3).
const (
	authMethodBasic = "client_secret_basic"
	authMethodPost  = "client_secret_post"
	authMethodNone  = "none"
)

// upstreamTimeout bounds each request to the upstream provider, as Python
// FastMCP's HTTP_TIMEOUT_SECONDS does.
const upstreamTimeout = 30 * time.Second

// maxUpstreamResponse caps how much of an upstream response is read.
const maxUpstreamResponse = 1 << 20

// upstreamClient makes an [Proxy]'s requests to the upstream token
// and revocation endpoints. It sends the same requests as Python
// FastMCP's AsyncOAuth2Client, which copies authlib's: a form body with
// empty parameters left out, and the client's credentials in a Basic
// header of the unescaped ID and secret, in the body, or only the ID in
// the body.
//
// It does not use golang.org/x/oauth2's Config, which cannot send a scope
// or other parameters with a refresh, does not return the whole token
// response, and escapes the credentials in the Basic header, which
// authlib does not. Errors from the provider are oauth2.RetrieveError.
type upstreamClient struct {
	clientID, clientSecret string
	method                 string
	http                   *http.Client
	now                    func() time.Time
}

// errUpstream is wrapped by every failure to get tokens from the upstream
// provider other than an OAuth error response.
var errUpstream = errors.New("oauth: the upstream token request failed")

// fetchToken redeems an authorization code, Python's fetch_token.
func (c *upstreamClient) fetchToken(ctx context.Context, tokenURL string, params url.Values) (map[string]any, error) {
	data := url.Values{"grant_type": {GrantAuthorizationCode}}
	addNonEmpty(data, params)
	return c.requestToken(ctx, tokenURL, data)
}

// refreshToken refreshes, Python's refresh_token. When the provider does
// not rotate the refresh token, the response gets the old one.
func (c *upstreamClient) refreshToken(ctx context.Context, tokenURL, refreshToken string, params url.Values) (map[string]any, error) {
	data := url.Values{"grant_type": {GrantRefreshToken}}
	if refreshToken != "" {
		data.Set("refresh_token", refreshToken)
	}
	addNonEmpty(data, params)
	token, err := c.requestToken(ctx, tokenURL, data)
	if err != nil {
		return nil, err
	}
	if _, ok := token["refresh_token"]; !ok {
		token["refresh_token"] = refreshToken
	}
	return token, nil
}

// addNonEmpty sets each parameter that has a value, as authlib drops the
// ones Python reads as false.
func addNonEmpty(data, params url.Values) {
	for name := range params {
		if value := params.Get(name); value != "" {
			data.Set(name, value)
		}
	}
}

// requestToken posts data to the token endpoint and returns the token
// response, with expires_at added from expires_in as authlib adds it.
func (c *upstreamClient) requestToken(ctx context.Context, tokenURL string, data url.Values) (map[string]any, error) {
	header := http.Header{
		"Accept":       {"application/json"},
		"Content-Type": {"application/x-www-form-urlencoded;charset=UTF-8"},
	}
	switch c.method {
	case authMethodBasic:
		credential, err := latin1(c.clientID + ":" + c.clientSecret)
		if err != nil {
			return nil, err
		}
		header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString(credential))
	case authMethodPost:
		data.Set("client_id", c.clientID)
		data.Set("client_secret", c.clientSecret)
	default:
		data.Set("client_id", c.clientID)
	}
	status, body, err := c.post(ctx, tokenURL, header, data)
	if err != nil {
		return nil, err
	}
	if status >= http.StatusInternalServerError {
		return nil, fmt.Errorf("%w: status %d", errUpstream, status)
	}
	token := map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&token); err != nil {
		return nil, fmt.Errorf("%w: the response is not a JSON object", errUpstream)
	}
	if code, ok := token["error"]; ok {
		// RetrieveError reads the status when it has no error code.
		retrieveErr := &oauth2.RetrieveError{Response: &http.Response{StatusCode: status, Status: strconv.Itoa(status)}, Body: body}
		retrieveErr.ErrorCode, _ = code.(string)
		retrieveErr.ErrorDescription, _ = token["error_description"].(string)
		return nil, retrieveErr
	}
	// Python reads a 4xx response without an error member as a token,
	// and fails later; refusing it here gives the same outcome sooner.
	if status >= http.StatusBadRequest {
		return nil, fmt.Errorf("%w: status %d", errUpstream, status)
	}
	if access, _ := token["access_token"].(string); access == "" {
		return nil, fmt.Errorf("%w: the response has no access_token", errUpstream)
	}
	if expiresAt, ok := intField(token, "expires_at"); ok {
		token["expires_at"] = expiresAt
	} else if expiresIn, ok := intField(token, "expires_in"); ok && expiresIn != 0 {
		token["expires_at"] = c.now().Unix() + expiresIn
	}
	return token, nil
}

// revoke asks the upstream revocation endpoint to revoke token (RFC
// 7009), authenticating with a Basic header when the proxy has a client
// secret and naming only its client ID otherwise. The response is not
// read: revocation is best effort, as in Python.
func (c *upstreamClient) revoke(ctx context.Context, revocationURL, token string) error {
	data := url.Values{"token": {token}}
	header := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}
	if c.clientSecret != "" {
		header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(c.clientID+":"+c.clientSecret)))
	} else {
		data.Set("client_id", c.clientID)
	}
	_, _, err := c.post(ctx, revocationURL, header, data)
	return err
}

// post sends a form to one of the upstream endpoints the proxy was
// configured with, and returns the response's status and body.
func (c *upstreamClient) post(ctx context.Context, target string, header http.Header, data url.Values) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, upstreamTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(data.Encode())) //nolint:gosec // The target is an endpoint from the proxy's options, not from a request.
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %w", errUpstream, err)
	}
	req.Header = header
	resp, err := c.http.Do(req) //nolint:gosec // The target is an endpoint from the proxy's options, not from a request.
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %w", errUpstream, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamResponse))
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %w", errUpstream, err)
	}
	return resp.StatusCode, body, nil
}

// latin1 encodes s as Latin-1, as authlib encodes Basic credentials, or
// fails for a character Latin-1 does not have.
func latin1(s string) ([]byte, error) {
	out := make([]byte, 0, len(s))
	for _, r := range s {
		if r > 0xff {
			return nil, errors.New("oauth: the upstream client ID and secret must be Latin-1 for client_secret_basic")
		}
		out = append(out, byte(r)) //nolint:gosec // r is at most 0xff here.
	}
	return out, nil
}

// intField reads a member of a token response as Python's int() does: a
// JSON number, with any fraction dropped, or a string of digits.
func intField(m map[string]any, name string) (int64, bool) {
	switch v := m[name].(type) {
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return n, true
		}
		f, err := v.Float64()
		return saturate(f), err == nil
	case float64:
		return saturate(v), true
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n, err == nil
	}
	return 0, false
}

// saturate converts f to an int64, holding a value past the int64 range
// at 2^62 or -2^62, where a plain conversion's result depends on the
// platform.
func saturate(f float64) int64 {
	return int64(max(min(f, 1<<62), -(1 << 62)))
}
