package skills

import (
	"cmp"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ExtensionID is the MCP extension that carries skills/list and skills/get.
const ExtensionID = "io.modelcontextprotocol/skills"

// Entry is one skill as skills/list and skills/get describe it.
type Entry struct {
	URI         string         `json:"uri"`
	Frontmatter map[string]any `json:"frontmatter"`
	Resources   []Resource     `json:"resources"`
}

// Resource is one file of a skill: its URI, SHA-256 digest, and size in
// bytes.
type Resource struct {
	URI    string `json:"uri"`
	Digest string `json:"digest"` // "sha256:<hex>"
	Size   int64  `json:"size"`
}

// ListParams are the parameters of skills/list. Cursor is empty for the
// first page, and the NextCursor of the previous page after that.
type ListParams struct {
	mcp.ParamsBase
	Cursor string `json:"cursor,omitempty"`
}

// ListResult is one page of the result of skills/list. NextCursor is empty
// on the last page.
type ListResult struct {
	mcp.ResultBase
	mcp.Cacheable
	Skills     []Entry `json:"skills"`
	NextCursor string  `json:"nextCursor,omitempty"`
}

// GetParams are the parameters of skills/get.
type GetParams struct {
	mcp.ParamsBase
	URI string `json:"uri"`
}

// GetResult is the result of skills/get.
type GetResult struct {
	mcp.ResultBase
	mcp.Cacheable
	Skill Entry `json:"skill"`
}

// MarshalJSON sends the fields 2026-07-28 requires on every result: a
// resultType of "complete", a cacheScope, which is Python FastMCP's default
// of "private" when none is set, and a skills array even when it is empty.
func (r ListResult) MarshalJSON() ([]byte, error) {
	// fields has ListResult's fields but not this method, so marshaling
	// it does not recurse, and embedding it marshals its fields inline.
	type fields ListResult
	r.CacheScope = cmp.Or(r.CacheScope, "private")
	if r.Skills == nil {
		r.Skills = []Entry{}
	}
	return json.Marshal(struct {
		fields
		ResultType string `json:"resultType"`
	}{fields(r), "complete"})
}

// MarshalJSON sends the fields 2026-07-28 requires on every result: a
// resultType of "complete" and a cacheScope, which is Python FastMCP's
// default of "private" when none is set.
func (r GetResult) MarshalJSON() ([]byte, error) {
	// fields has GetResult's fields but not this method; see ListResult.
	type fields GetResult
	r.CacheScope = cmp.Or(r.CacheScope, "private")
	return json.Marshal(struct {
		fields
		ResultType string `json:"resultType"`
	}{fields(r), "complete"})
}

// DirectoryMIMEType is the MIME type of a child of a directory that is
// itself a directory, as resources/directory/read lists it.
const DirectoryMIMEType = "inode/directory"

// ReadDirectoryParams are the parameters of resources/directory/read. URI
// is a directory URI without a trailing slash, such as
// skill://review/references. Cursor is empty for the first page, and the
// NextCursor of the previous page after that.
type ReadDirectoryParams struct {
	mcp.ParamsBase
	URI    string `json:"uri"`
	Cursor string `json:"cursor,omitempty"`
}

// ReadDirectoryResult is one page of the result of
// resources/directory/read: the direct children of a directory, each a
// resource whose MIME type is [DirectoryMIMEType] when it is a directory
// too. NextCursor is empty on the last page.
type ReadDirectoryResult struct {
	mcp.ResultBase
	mcp.Cacheable
	Resources  []*mcp.Resource `json:"resources"`
	NextCursor string          `json:"nextCursor,omitempty"`
}

// MarshalJSON sends the fields 2026-07-28 requires on every result, as
// [ListResult] does, and a resources array even when it is empty.
func (r ReadDirectoryResult) MarshalJSON() ([]byte, error) {
	// fields has ReadDirectoryResult's fields but not this method; see
	// ListResult.
	type fields ReadDirectoryResult
	r.CacheScope = cmp.Or(r.CacheScope, "private")
	if r.Resources == nil {
		r.Resources = []*mcp.Resource{}
	}
	return json.Marshal(struct {
		fields
		ResultType string `json:"resultType"`
	}{fields(r), "complete"})
}

// FileURI returns the skill:// URI of file in the skill served at
// skillPath. Both parts are percent-encoded as Python's
// urllib.parse.quote(x, safe="/") does, so the URI is byte for byte the one
// Python and TypeScript FastMCP servers use.
func FileURI(skillPath, file string) string {
	return "skill://" + quote(skillPath) + "/" + quote(file)
}

// quote keeps A-Z, a-z, 0-9, "_.-~", and "/", and percent-encodes every
// other byte. url.PathEscape keeps "+&=:@$" as well, which would give URIs
// that Python peers do not recognize.
func quote(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("_.-~/", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}

// unquote decodes %XX escapes as Python's urllib.parse.unquote does: an
// escape that is not two hex digits stays as written, and bytes that are
// not UTF-8 become U+FFFD.
func unquote(s string) string {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			v, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			b = append(b, byte(v))
			i += 2
			continue
		}
		b = append(b, s[i])
	}
	return strings.ToValidUTF8(string(b), "�")
}

func isHex(c byte) bool {
	return strings.IndexByte("0123456789abcdefABCDEF", c) >= 0
}

// pythonJSONString encodes s as Python's json.dumps does by default: every
// character outside printable ASCII is a \u escape.
func pythonJSONString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			writePythonRune(&b, r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func writePythonRune(b *strings.Builder, r rune) {
	if r >= ' ' && r <= '~' {
		b.WriteRune(r)
		return
	}
	units := utf16.Encode([]rune{r})
	for _, u := range units {
		b.WriteString(`\u`)
		hex := strconv.FormatUint(uint64(u), 16)
		b.WriteString(strings.Repeat("0", 4-len(hex)) + hex)
	}
}
