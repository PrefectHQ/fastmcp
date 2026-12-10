package fastmcp

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// invalidTokenDescription is Python FastMCP's error_description for a
// bearer token that did not verify, which tells a person what to do.
const invalidTokenDescription = "Authentication failed. The provided bearer token is invalid, expired, " +
	"or no longer recognized by the server. To resolve: clear authentication tokens in your MCP client " +
	"and reconnect. Your client should automatically re-register and obtain new tokens."

// bearer is Python FastMCP's RequireAuthMiddleware in front of the MCP
// endpoint, with the MCP SDK's BearerAuthBackend that it relies on. The
// responses match Python's byte for byte, because clients parse the
// challenge to find where to get a token.
type bearer struct {
	provider AuthProvider
	// required is read once, as Python reads the provider's required
	// scopes when it builds the app.
	required []string
	// challenge holds the scope and resource_metadata parameters that every
	// challenge carries.
	challenge []string
	next      http.Handler
}

// newBearer returns the bearer check for provider in front of next.
// metadataURL is the protected resource metadata URL to advertise, or ""
// when the provider serves none.
func newBearer(provider AuthProvider, metadataURL string, next http.Handler) http.Handler {
	b := &bearer{provider: provider, required: provider.RequiredScopes(), next: next}
	if scopes := provider.ChallengeScopes(nil); len(scopes) > 0 {
		b.challenge = append(b.challenge, `scope=`+quoted(strings.Join(scopes, " ")))
	}
	if metadataURL != "" {
		b.challenge = append(b.challenge, `resource_metadata=`+quoted(metadataURL))
	}
	return b
}

func (b *bearer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	values := r.Header.Values("Authorization")
	// Per RFC 6750 section 3.1, a request with no bearer credentials gets a
	// challenge with no error, which is how a client learns that it has to
	// start the OAuth flow. Another scheme, such as Basic, counts as none.
	if !slices.ContainsFunc(values, isBearer) {
		b.missing(w)
		return
	}
	token, err := b.verify(r, values[0])
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("Internal Server Error"))
		return
	}
	if token == nil {
		b.refuse(w, http.StatusUnauthorized, "invalid_token", invalidTokenDescription)
		return
	}
	for _, scope := range b.required {
		if !slices.Contains(token.Scopes, scope) {
			b.refuse(w, http.StatusForbidden, "insufficient_scope", "Required scope: "+scope)
			return
		}
	}
	b.next.ServeHTTP(w, r.WithContext(withAccessToken(r.Context(), token)))
}

// isBearer reports whether an Authorization value has the Bearer scheme,
// in any case, followed by a space.
func isBearer(value string) bool {
	return len(value) >= 7 && strings.EqualFold(value[:7], "bearer ")
}

// verify returns the token that the first Authorization header carries, or
// nil when it is not valid, as the SDK's BearerAuthBackend reads only the
// first. It returns an error only when the provider could not tell.
func (b *bearer) verify(r *http.Request, value string) (*VerifiedToken, error) {
	if !isBearer(value) {
		return nil, nil
	}
	token, err := b.provider.VerifyToken(r.Context(), value[7:])
	if errors.Is(err, ErrInvalidToken) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("fastmcp: verifying a bearer token: %w", err)
	}
	if token == nil || !token.ExpiresAt.IsZero() && token.ExpiresAt.Unix() < time.Now().Unix() {
		return nil, nil
	}
	return token, nil
}

func (b *bearer) missing(w http.ResponseWriter) {
	challenge := "Bearer"
	if len(b.challenge) > 0 {
		challenge += " " + strings.Join(b.challenge, ", ")
	}
	w.Header().Set("WWW-Authenticate", challenge)
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusUnauthorized)
}

// refuse writes an OAuth error with its challenge, and a JSON body in
// Python's json.dumps format, which clients may compare as text.
func (b *bearer) refuse(w http.ResponseWriter, status int, code, description string) {
	params := append([]string{`error=` + quoted(code), `error_description=` + quoted(description)}, b.challenge...)
	body := `{"error": ` + pythonJSONString(code) + `, "error_description": ` + pythonJSONString(description) + `}`
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("WWW-Authenticate", "Bearer "+strings.Join(params, ", "))
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

// challengeEscapes escapes a challenge parameter's value.
var challengeEscapes = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// quoted returns s as an RFC 9110 quoted-string, so that a value with a
// quote, such as a misconfigured scope, cannot end the parameter early and
// add another. A value without quotes or backslashes, as every valid scope
// is, comes out as Python FastMCP writes it.
func quoted(s string) string {
	return `"` + challengeEscapes.Replace(s) + `"`
}

// pythonJSONString returns s as Python's json.dumps writes a string, with
// every character outside ASCII escaped.
func pythonJSONString(s string) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			out.WriteString(`\"`)
		case '\\':
			out.WriteString(`\\`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		case '\b':
			out.WriteString(`\b`)
		case '\f':
			out.WriteString(`\f`)
		default:
			switch {
			case r >= 0x20 && r < 0x7f:
				out.WriteRune(r)
			case r > 0xffff:
				r -= 0x10000
				fmt.Fprintf(&out, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
			default:
				fmt.Fprintf(&out, `\u%04x`, r)
			}
		}
	}
	out.WriteByte('"')
	return out.String()
}
