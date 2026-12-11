package fastmcp

import (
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
	// A verifier may keep the bearer token among the claims, as the debug
	// verifier does.
	out.Claims = make(map[string]any, len(t.Claims))
	for key, value := range t.Claims {
		if text, ok := value.(string); (ok && t.Token != "" && strings.Contains(text, t.Token)) || slices.Contains(secretClaims, key) {
			value = redacted
		}
		out.Claims[key] = value
	}
	return out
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
