package middleware

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/internal/must"
	"github.com/prefectlabs/fastmcp-go/internal/responsecache"
)

// tasksExtensionID is the identifier of the tasks extension, which the
// tasks package defines as ExtensionID. The package is not imported, so
// that a server without tasks does not link it.
const tasksExtensionID = "io.modelcontextprotocol/tasks"

// keyBuilder hashes the parts of a cache key. Each part is written with
// its length, so no two lists of parts hash the same input.
type keyBuilder struct{ buf bytes.Buffer }

func (k *keyBuilder) add(parts ...string) *keyBuilder {
	for _, p := range parts {
		_ = binary.Write(&k.buf, binary.BigEndian, uint64(len(p)))
		k.buf.WriteString(p)
	}
	return k
}

func (k *keyBuilder) sum() string {
	digest := sha256.Sum256(k.buf.Bytes())
	return hex.EncodeToString(digest[:])
}

// callerPartition distinguishes authenticated callers by token and identity.
// Tokenless callers on different transports can have different visibility.
func callerPartition(ctx context.Context, partition func(context.Context) string) []string {
	parts := []string{"anonymous", fastmcp.Transport(ctx)}
	if token, ok := fastmcp.AccessToken(ctx); ok {
		// Introspection can return new scopes or claims for the same token.
		value, err := json.Marshal(token)
		if err != nil {
			return nil
		}
		parts = []string{"token", string(value)}
	}
	if partition != nil {
		parts = append(parts, partition(ctx))
	}
	return parts
}

// requestKey returns the cache key of a request. Besides the caller, it
// holds the server's change generation, so that anything that changes
// what a caller sees (a disabled component, a new version filter, a rule
// the caller set) makes the next request a miss instead of a stale hit,
// and the version a request selects, which Python also keys on.
func (m *ResponseCachingMiddleware) requestKey(ctx context.Context, meta mcp.Meta, parts ...string) string {
	b := &keyBuilder{}
	caller := callerPartition(ctx, m.partition)
	if caller == nil {
		return ""
	}
	b.add(caller...)
	// A client that declared the tasks extension may be answered with a
	// task where one that did not is answered at once, so the two never
	// share an entry.
	var generation uint64
	if scope := responsecache.From(ctx); scope != nil {
		b.add(scope.ServerID)
		generation = scope.Generation
	}
	b.add(strconv.FormatUint(generation, 10), versionSelector(meta), strconv.FormatBool(fastmcp.ClientSupportsExtension(ctx, tasksExtensionID)))
	return b.add(parts...).sum()
}

// versionSelector returns the version a request names in
// _meta.fastmcp.version, as canonical JSON, so equivalent selectors share
// a key and a string cannot collide with a range.
func versionSelector(meta mcp.Meta) string {
	ns, _ := meta["fastmcp"].(map[string]any)
	version, ok := ns["version"]
	if !ok || version == nil {
		return ""
	}
	return canonicalJSON(version)
}

// canonicalJSON writes v with sorted keys and no spaces.
func canonicalJSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%#v", v)
	}
	return string(data)
}

// canonicalArguments sorts distinct object members. Go decodes repeated
// fields and case aliases in wire order, so those requests keep that order.
func canonicalArguments(raw json.RawMessage) (string, bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "null", true
	}
	if !json.Valid(raw) {
		return "", false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	value, sortable := argumentValue(dec)
	if !sortable {
		return string(raw), true
	}
	return canonicalJSON(value), true
}

// argumentValue reads one value from a validated document. Folding member
// names detects keys that could assign the same field in a Go struct.
func argumentValue(dec *json.Decoder) (any, bool) {
	token := must.Value(dec.Token())
	switch token {
	case json.Delim('{'):
		obj := map[string]any{}
		seen := map[string]bool{}
		for dec.More() {
			key, _ := must.Value(dec.Token()).(string)
			folded := strings.Map(foldArgumentRune, key)
			if seen[folded] {
				return nil, false
			}
			seen[folded] = true
			value, ok := argumentValue(dec)
			if !ok {
				return nil, false
			}
			obj[key] = value
		}
		must.Value(dec.Token())
		return obj, true
	case json.Delim('['):
		array := []any{}
		for dec.More() {
			value, ok := argumentValue(dec)
			if !ok {
				return nil, false
			}
			array = append(array, value)
		}
		must.Value(dec.Token())
		return array, true
	default:
		return token, true
	}
}

// foldArgumentRune represents a case-insensitive JSON field name with the
// lowest code point in each Unicode simple-fold equivalence class.
func foldArgumentRune(r rune) rune {
	lowest := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		lowest = min(lowest, next)
	}
	return lowest
}
