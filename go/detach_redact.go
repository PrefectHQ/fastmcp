package fastmcp

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
)

// redacted stands in for a credential in printed output.
const redacted = "<redacted>"

// isCredentialHeader reports whether the header with this name holds a
// credential: one of the credential headers [Headers] withholds, or any
// header whose name says it carries a key, token, secret, password, or
// session, such as X-Api-Key. Printing a [RequestSnapshot] replaces the
// values of these headers.
func isCredentialHeader(name string) bool {
	canonical := http.CanonicalHeaderKey(name)
	if slices.Contains(credentialHeaders, canonical) {
		return true
	}
	lower := strings.ReplaceAll(strings.ToLower(canonical), "_", "-")
	return slices.ContainsFunc(credentialWords, func(word string) bool { return strings.Contains(lower, word) })
}

// credentialWords are the parts of a header name that mark its value as a
// credential.
var credentialWords = []string{
	"api-key", "apikey", "subscription-key", "functions-key", "dpop",
	"token", "secret", "password", "session", "auth", "cookie", "credential",
}

// snapshotFields has the fields of a RequestSnapshot and none of its
// methods, so that formatting one does not call Format again.
type snapshotFields RequestSnapshot

// withoutCredentials returns a copy of s that is safe to print: the
// credential headers hold "<redacted>", and the access token, which prints
// itself redacted, is kept.
func (s RequestSnapshot) withoutCredentials() snapshotFields {
	out := snapshotFields(s)
	if s.Header != nil {
		out.Header = make(http.Header, len(s.Header))
		for name, values := range s.Header {
			if isCredentialHeader(name) {
				values = []string{redacted}
			}
			out.Header[name] = values
		}
	}
	return out
}

// String returns the snapshot as text, with the credential headers and
// the access token redacted.
func (s RequestSnapshot) String() string {
	return strings.Replace(fmt.Sprintf("%+v", s.withoutCredentials()), "{", "RequestSnapshot{", 1)
}

// Format prints String for every verb, so that no verb, such as %d or
// %#v, prints the fields as they are.
func (s RequestSnapshot) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, s.String())
}

// LogValue makes a snapshot logged as a [slog] attribute print without
// its credentials, in every handler, including one that encodes JSON.
func (s RequestSnapshot) LogValue() slog.Value {
	safe := s.withoutCredentials()
	attrs := []slog.Attr{slog.String("id", safe.ID), slog.String("method", safe.Method)}
	if safe.Header != nil {
		attrs = append(attrs, slog.Any("header", map[string][]string(safe.Header)))
	}
	if safe.Meta != nil {
		attrs = append(attrs, slog.Any("meta", safe.Meta))
	}
	if safe.AccessToken != nil {
		attrs = append(attrs, slog.Any("accessToken", safe.AccessToken))
	}
	return slog.GroupValue(attrs...)
}
