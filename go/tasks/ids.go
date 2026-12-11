package tasks

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"strings"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// newTaskID returns 32 random bytes in unpadded base64url, as Python's
// secrets.token_urlsafe(32), so a task ID cannot be guessed.
func newTaskID() string {
	return base64.RawURLEncoding.EncodeToString(randomBytes(32))
}

// newInputKey returns a key for one input request of task id, unique over
// the task's life as the extension requires, as Python FastMCP mints
// them: the task ID and 8 random bytes in hex.
func newInputKey(id string) string {
	return id + ":" + hex.EncodeToString(randomBytes(8))
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	// crypto/rand.Read never returns an error; it crashes the program
	// when the system's source fails.
	_, _ = rand.Read(b)
	return b
}

// scopePrefix returns the keyspace of the caller in ctx: "auth:" and the
// caller's scope, or "anon" for a request without a token, as Python
// FastMCP's task_redis_prefix. The scope is the client ID and the token's
// subject, "client|sub", or the client ID alone when the token has no
// subject, so that users of one OAuth client do not share tasks. A task is
// found only in the keyspace it was created in, so another caller's task
// is not found. Each part is quoted on its own, so client "x|y" is not
// the user "y" of client "x", which Python FastMCP's scope, quoted after
// the join, cannot tell apart.
func scopePrefix(ctx context.Context) string {
	token, ok := fastmcp.AccessToken(ctx)
	if !ok {
		return "anon"
	}
	scope := quote(token.ClientID)
	if token.Subject != "" {
		scope += "|" + quote(token.Subject)
	}
	return "auth:" + scope
}

// quote percent-encodes every byte but letters, digits, and "_.-~", as
// Python's urllib.parse.quote(s, safe=""), so a scope cannot contain the
// ":" that separates the parts of a key.
func quote(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("_.-~", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&15])
	}
	return b.String()
}
