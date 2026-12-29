package fastmcp

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
)

// tokenFields has the fields of a VerifiedToken and none of its methods,
// so that formatting one does not call Format again.
type tokenFields VerifiedToken

// secretClaims are claim names that hold a credential.
var secretClaims = []string{"token", "access_token", "refresh_token", "id_token", "client_secret"}

// withoutToken returns a copy of t that is safe to print.
func (t VerifiedToken) withoutToken() tokenFields {
	out := tokenFields(t)
	out.Token = redacted
	r := claimRedactor{token: t.Token, remaining: 1024}
	out.Claims, _ = r.value(t.Claims).(map[string]any)
	return out
}

// A custom verifier can supply cyclic or shared containers. Limit the
// total number of entries copied for logging, even across repeated visits.
type claimRedactor struct {
	token     string
	remaining int
}

func (r *claimRedactor) containsToken(text string) bool {
	return r.token != "" && strings.Contains(text, r.token)
}

func (r *claimRedactor) value(value any) any {
	switch v := value.(type) {
	case map[string]any:
		if len(v) > r.remaining {
			return redacted
		}
		r.remaining -= len(v)
		out := make(map[string]any, len(v))
		for key, item := range v {
			if r.containsToken(key) {
				continue
			}
			if slices.Contains(secretClaims, key) {
				out[key] = redacted
			} else {
				out[key] = r.value(item)
			}
		}
		return out
	case []any:
		if len(v) > r.remaining {
			return redacted
		}
		r.remaining -= len(v)
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = r.value(item)
		}
		return out
	case nil, bool, float64, json.Number, string:
		// Reloading a JSON snapshot can turn a json.Number into a float64.
		// Check the text fmt will print for either representation.
		if r.containsToken(fmt.Sprint(v)) {
			return redacted
		}
		return v
	default:
		// Only JSON-decoded types have a known representation.
		return redacted
	}
}

// String returns the token's details as text, with the bearer token itself
// redacted.
func (t VerifiedToken) String() string {
	return strings.Replace(fmt.Sprintf("%+v", t.withoutToken()), "{", "VerifiedToken{", 1)
}

// Format prints String for every verb, so that no verb, such as %d or
// %#v, prints the bearer token.
func (t VerifiedToken) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, t.String())
}

// LogValue makes a token logged as a [slog] attribute print without the
// bearer token, in every handler, including one that encodes JSON.
func (t VerifiedToken) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("clientID", t.ClientID),
		slog.Any("scopes", t.Scopes),
		slog.String("subject", t.Subject),
		slog.Time("expiresAt", t.ExpiresAt),
		slog.String("resource", t.Resource),
	)
}
