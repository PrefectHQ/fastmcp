package providers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

// defaultAPITimeout bounds each request a verifier makes to a provider's
// API, as Python's timeout_seconds default does.
const defaultAPITimeout = 10 * time.Second

// maxAPIResponse caps a provider API response a verifier reads, so a
// hostile or broken endpoint cannot exhaust memory.
const maxAPIResponse = 1 << 20

// apiClient returns client, or a client with timeout that follows no
// redirects, so a token is never sent to a host the provider redirects to.
func apiClient(client *http.Client, timeout time.Duration) *http.Client {
	if client != nil {
		return client
	}
	return &http.Client{
		Timeout:       cmp.Or(timeout, defaultAPITimeout),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// apiResponse is a provider API's answer.
type apiResponse struct {
	status int
	header http.Header
	body   []byte
}

// send sends req with client and reads at most maxAPIResponse bytes of
// the answer.
func send(client *http.Client, req *http.Request) (*apiResponse, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponse))
	if err != nil {
		return nil, err
	}
	return &apiResponse{status: resp.StatusCode, header: resp.Header, body: body}, nil
}

// getWithToken GETs url with token as the bearer and headers added.
func getWithToken(ctx context.Context, client *http.Client, url, token string, headers map[string]string) (*apiResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return send(client, req)
}

// errUnavailable is the error a verifier returns when it cannot tell
// whether a token is valid, such as when the provider's API fails. It
// does not wrap fastmcp.ErrInvalidToken, so the server answers 500 and
// the client does not throw away a good token.
func errUnavailable(provider, format string, args ...any) error {
	return fmt.Errorf("providers: %s token verification unavailable: %s", provider, fmt.Sprintf(format, args...))
}

// hasScopes reports whether have includes every scope in need.
func hasScopes(have, need []string) bool {
	for _, s := range need {
		if !slices.Contains(have, s) {
			return false
		}
	}
	return true
}

// splitScopes splits a space-separated scope string.
func splitScopes(s string) []string {
	return strings.Fields(s)
}

// mergeParams returns defaults with params laid over them, so a caller's
// parameter wins over the provider's.
func mergeParams(defaults, params map[string]string) map[string]string {
	merged := maps.Clone(defaults)
	maps.Copy(merged, params)
	return merged
}

// requireField returns an error naming field when value is empty.
func requireField(provider, field, value string) error {
	if value == "" {
		return errors.New("providers: " + provider + " needs " + field)
	}
	return nil
}
