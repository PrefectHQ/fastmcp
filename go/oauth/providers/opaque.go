package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// opaqueAPIGet GETs a provider's userinfo-style endpoint with token as
// the bearer and returns the JSON object it answers. A refusal of the
// token wraps fastmcp.ErrInvalidToken; a failure that says nothing about
// the token, such as a transport error, a server error, a rate limit, or
// a body that is not a JSON object, is errUnavailable.
func opaqueAPIGet(ctx context.Context, client *http.Client, logger *slog.Logger, provider, url, token, userAgent string) (map[string]any, error) {
	resp, err := getWithToken(ctx, client, url, token, map[string]string{"User-Agent": userAgent})
	if err != nil {
		logger.Warn(provider+" token verification unavailable", "error", err)
		return nil, errUnavailable(provider, "a transport error")
	}
	return opaqueAPIObject(logger, provider, resp)
}

// opaqueAPIObject returns the JSON object of a provider API's answer, or
// the error opaqueAPIGet describes.
func opaqueAPIObject(logger *slog.Logger, provider string, resp *apiResponse) (map[string]any, error) {
	switch {
	case opaqueAPIUnavailable(resp.status):
		logger.Warn(provider+" token verification unavailable", "status", resp.status)
		return nil, errUnavailable(provider, "HTTP %d", resp.status)
	case resp.status != http.StatusOK:
		return nil, fmt.Errorf("%w: %s answered %d", fastmcp.ErrInvalidToken, provider, resp.status)
	}
	var body map[string]any
	if err := json.Unmarshal(resp.body, &body); err != nil || body == nil {
		logger.Warn(provider + " token verification returned a body that is not a JSON object")
		return nil, errUnavailable(provider, "an invalid response")
	}
	return body, nil
}

// opaqueAPIUnavailable reports whether an API status is temporary, a
// server error or a rate limit, rather than a verdict on the token.
func opaqueAPIUnavailable(status int) bool {
	return status >= 500 || status == http.StatusTooManyRequests
}

// firstTruthy returns the first value that Python would read as true:
// not nil, not empty, not false, and not zero.
func firstTruthy(values ...any) any {
	for _, v := range values {
		switch t := v.(type) {
		case nil:
			continue
		case string:
			if t == "" {
				continue
			}
		case bool:
			if !t {
				continue
			}
		case float64:
			if t == 0 {
				continue
			}
		case []any:
			if len(t) == 0 {
				continue
			}
		case map[string]any:
			if len(t) == 0 {
				continue
			}
		}
		return v
	}
	return nil
}

// parseScopeValue reads scopes as Python FastMCP's parse_scopes does: a
// list of values, a JSON array in a string, or a string separated by
// spaces or commas. Anything else has no scopes.
func parseScopeValue(value any) []string {
	var items []any
	switch v := value.(type) {
	case []any:
		items = v
	case string:
		trimmed := strings.TrimSpace(v)
		if strings.HasPrefix(trimmed, "[") && json.Unmarshal([]byte(trimmed), &items) == nil {
			break
		}
		return strings.Fields(strings.ReplaceAll(trimmed, ",", " "))
	}
	scopes := []string{}
	for _, item := range items {
		if s := strings.TrimSpace(jsonString(item)); s != "" {
			scopes = append(scopes, s)
		}
	}
	return scopes
}
