package events

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// Subscription IDs, webhook-ids, and store keys are SHA-256 digests of
// JSON that Python FastMCP writes with json.dumps(parts, sort_keys=True,
// separators=(",", ":")). Replicas of either port share a store and send
// to the same receivers, so this file writes that JSON byte for byte:
// keys sorted, non-ASCII escaped as \uXXXX, and numbers as Python prints
// the int or float that json.loads made of them.

// digest returns the hex SHA-256 of parts as Python's _digest encodes
// them. Each part is nil, a bool, a string, a json.Number, a []any, or a
// map[string]any, as decodeJSON returns them.
func digest(parts ...any) string {
	var buf bytes.Buffer
	writePython(&buf, parts)
	sum := sha256.Sum256(buf.Bytes())
	return hex.EncodeToString(sum[:])
}

// decodeJSON decodes raw, keeping numbers as written so writePython can
// print them as Python would.
func decodeJSON(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	err := dec.Decode(&v)
	return v, err
}

func writePython(buf *bytes.Buffer, v any) {
	switch v := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		buf.WriteString(strconv.FormatBool(v))
	case string:
		writePythonString(buf, v)
	case json.Number:
		buf.WriteString(pythonNumber(v))
	case []any:
		buf.WriteByte('[')
		for i, e := range v {
			if i > 0 {
				buf.WriteByte(',')
			}
			writePython(buf, e)
		}
		buf.WriteByte(']')
	case map[string]any:
		buf.WriteByte('{')
		for i, k := range slices.Sorted(maps.Keys(v)) {
			if i > 0 {
				buf.WriteByte(',')
			}
			writePythonString(buf, k)
			buf.WriteByte(':')
			writePython(buf, v[k])
		}
		buf.WriteByte('}')
	}
}

// writePythonString writes s as json.dumps does with ensure_ascii: the
// short escapes, \u00XX for other control characters, and every non-ASCII
// character as \uXXXX, in surrogate pairs past U+FFFF.
func writePythonString(buf *bytes.Buffer, s string) {
	buf.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			buf.WriteString(`\"`)
		case r == '\\':
			buf.WriteString(`\\`)
		case r == '\n':
			buf.WriteString(`\n`)
		case r == '\r':
			buf.WriteString(`\r`)
		case r == '\t':
			buf.WriteString(`\t`)
		case r == '\b':
			buf.WriteString(`\b`)
		case r == '\f':
			buf.WriteString(`\f`)
		case r < 0x20 || r >= 0x7f && r <= 0xffff:
			fmt.Fprintf(buf, `\u%04x`, r)
		case r > 0xffff:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(buf, `\u%04x\u%04x`, hi, lo)
		default:
			buf.WriteRune(r)
		}
	}
	buf.WriteByte('"')
}

// pythonNumber returns n as Python prints what json.loads made of it: an
// int, with its digits as they are, or a float, in repr's shortest form.
func pythonNumber(n json.Number) string {
	s := string(n)
	if !strings.ContainsAny(s, ".eE") {
		i, _ := new(big.Int).SetString(s, 10)
		return i.String()
	}
	// Out of range parses to an infinity, as Python's float() does.
	f, _ := strconv.ParseFloat(s, 64)
	return pythonFloat(f)
}

// pythonFloat returns repr(f): positional notation with at least one
// decimal for exponents from -4 to 15, and scientific notation otherwise.
func pythonFloat(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}
	sci := strconv.FormatFloat(f, 'e', -1, 64)
	exp, _ := strconv.Atoi(sci[strings.IndexByte(sci, 'e')+1:])
	if exp < -4 || exp >= 16 {
		return sci
	}
	fixed := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(fixed, ".") {
		fixed += ".0"
	}
	return fixed
}

// pythonISO returns t as Python's datetime.isoformat writes it, with
// "+00:00" written "Z", as Python FastMCP's _iso does: microseconds only
// when there are any.
func pythonISO(t time.Time) string {
	t = t.Truncate(time.Microsecond)
	layout := "2006-01-02T15:04:05"
	if t.Nanosecond() != 0 {
		layout += ".000000"
	}
	return t.Format(layout + "Z07:00")
}

// principal returns who token represents, as Python's current_principal
// writes it: the JSON array of its client ID, its iss claim, and its
// subject, with null for the parts it lacks.
func principal(token *fastmcp.VerifiedToken) string {
	parts := []any{token.ClientID, nil, nil}
	if iss, ok := token.Claims["iss"]; ok && iss != nil {
		parts[1] = fmt.Sprint(iss)
	}
	if token.Subject != "" {
		parts[2] = token.Subject
	}
	var buf bytes.Buffer
	writePython(&buf, parts)
	return buf.String()
}
