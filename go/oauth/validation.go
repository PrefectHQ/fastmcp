package oauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
)

// fieldErrors collects validation errors in the form the MCP SDK reports
// them, from pydantic: one "location: message" line for each, in the order
// of the model's fields. Clients show error_description to people, and some
// compare it, so the words follow pydantic's.
type fieldErrors []string

func (e *fieldErrors) add(loc, msg string) { *e = append(*e, loc+": "+msg) }

func (e fieldErrors) String() string { return strings.Join(e, "\n") }

const (
	msgRequired  = "Field required"
	msgString    = "Input should be a valid string"
	msgArray     = "Input should be a valid array"
	msgURLType   = "URL input should be a string or URL"
	msgURLScheme = "URL scheme should be 'http' or 'https'"
)

// literalMessage is pydantic's message for a value outside a Literal.
func literalMessage(allowed ...string) string {
	quoted := make([]string, len(allowed))
	for i, a := range allowed {
		quoted[i] = "'" + a + "'"
	}
	if len(quoted) == 1 {
		return "Input should be " + quoted[0]
	}
	return "Input should be " + strings.Join(quoted[:len(quoted)-1], ", ") + " or " + quoted[len(quoted)-1]
}

// urlMessage is pydantic's message for a string that is no URL.
func urlMessage(raw string) string {
	_, problem := parseURL(raw)
	return "Input should be a valid URL, " + problem
}

// checkURL normalizes a URL field. It reports false, and adds the error,
// when raw is no URL; preserveEmptyPath keeps http://host as it is, as the
// MCP SDK's client metadata models do.
func checkURL(errs *fieldErrors, loc, raw string, preserveEmptyPath bool) (string, bool) {
	normalized, ok := normalizeURL(raw)
	if !ok {
		errs.add(loc, urlMessage(raw))
		return "", false
	}
	if preserveEmptyPath {
		normalized = keepEmptyPath(raw, normalized)
	}
	return normalized, true
}

// maxRedirectURILength caps a redirect URI, in bytes. Anyone can send one
// up to the 4 MiB body limit, and reading it, and matching it against the
// patterns a client's document lists, costs time in proportion to its
// length, so a longer one is refused before it is read. Real redirect URIs
// are far shorter. Python FastMCP has no cap.
const maxRedirectURILength = 2048

// msgURLTooLong is the error for a redirect URI over maxRedirectURILength,
// worded as pydantic's url_too_long.
const msgURLTooLong = "URL should have at most 2048 bytes"

// checkRedirectURI normalizes a redirect_uri parameter as checkURL does,
// and refuses one over maxRedirectURILength without reading it.
func checkRedirectURI(errs *fieldErrors, loc, raw string) (string, bool) {
	if len(raw) > maxRedirectURILength {
		errs.add(loc, msgURLTooLong)
		return "", false
	}
	return checkURL(errs, loc, raw, false)
}

// keepEmptyPath drops the "/" that normalization gives a special-scheme
// URL whose path was empty, as pydantic does with url_preserve_empty_path,
// so http://localhost:3000 stays as the client registered it.
func keepEmptyPath(raw, normalized string) string {
	scheme, rest, _ := strings.Cut(normalized, "://")
	if !isSpecialScheme(scheme) {
		return normalized
	}
	slash := strings.IndexAny(rest, "/?#")
	if slash < 0 || rest[slash] != '/' || slash+1 < len(rest) && rest[slash+1] != '?' && rest[slash+1] != '#' {
		return normalized
	}
	trimmed := strings.TrimFunc(raw, pyC0OrSpace)
	afterScheme := trimmed[strings.IndexByte(trimmed, ':')+1:]
	authority := strings.TrimLeft(afterScheme, `/\`)
	if end := strings.IndexAny(authority, `/\?#`); end >= 0 && (authority[end] == '/' || authority[end] == '\\') {
		return normalized
	}
	return scheme + "://" + rest[:slash] + rest[slash+1:]
}

// jsonMembers decodes a JSON object into its members, for a model that
// reads them one by one. It reports pydantic's message when data is not
// JSON or not an object.
func jsonMembers(data []byte) (map[string]json.RawMessage, string) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil || dec.More() {
		return nil, ": Invalid JSON: " + jsonErrorText(data, err)
	}
	if _, ok := v.(map[string]any); !ok {
		return nil, ": Input should be an object"
	}
	var members map[string]json.RawMessage
	_ = json.Unmarshal(data, &members)
	return members, ""
}

// jsonErrorText describes why data is not JSON. A body that ends early
// gets the words of pydantic's parser, which clients most often see; any
// other error gets Go's.
func jsonErrorText(data []byte, err error) string {
	if err == nil {
		return "trailing characters"
	}
	if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return err.Error()
	}
	line := bytes.Count(data, []byte("\n")) + 1
	column := len(data) - (bytes.LastIndexByte(data, '\n') + 1)
	return "EOF while parsing " + unfinished(data) + " at line " + strconv.Itoa(line) + " column " + strconv.Itoa(column)
}

// unfinished names what a JSON text that ends early was in the middle of.
func unfinished(data []byte) string {
	var open []byte
	inString, escaped := false, false
	last := byte(0)
	for _, c := range data {
		switch {
		case inString && escaped:
			escaped = false
		case inString && c == '\\':
			escaped = true
		case inString && c == '"':
			inString = false
		case inString:
		case c == '"':
			inString = true
		case c == '{' || c == '[':
			open = append(open, c)
		case c == '}' || c == ']':
			if len(open) > 0 {
				open = open[:len(open)-1]
			}
		}
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			last = c
		}
	}
	switch {
	case inString:
		return "a string"
	case len(open) == 0 || last == ':' || last == ',' && open[len(open)-1] == '[':
		return "a value"
	case open[len(open)-1] == '{':
		return "an object"
	default:
		return "a list"
	}
}

// isNull reports a member that is JSON null.
func isNull(raw json.RawMessage) bool { return string(bytes.TrimSpace(raw)) == "null" }

// jsonString reads a member that must be a string.
func jsonString(errs *fieldErrors, loc string, raw json.RawMessage) (string, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		errs.add(loc, msgString)
		return "", false
	}
	return s, true
}

// jsonStrings reads a member that must be an array of strings.
func jsonStrings(errs *fieldErrors, loc string, raw json.RawMessage) ([]string, bool) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || isNull(raw) {
		errs.add(loc, msgArray)
		return nil, false
	}
	out := make([]string, 0, len(items))
	ok := true
	for i, item := range items {
		s, itemOK := jsonString(errs, loc+"."+strconv.Itoa(i), item)
		ok = ok && itemOK
		out = append(out, s)
	}
	return out, ok
}
