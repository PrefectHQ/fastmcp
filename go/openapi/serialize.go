package openapi

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// scalarString writes a value as Python FastMCP writes a parameter
// value: booleans as true and false, numbers as Python prints them, and
// strings as they are. Python writes an array or object nested in a
// parameter as its own repr; this package writes it as JSON, and null as
// null.
func scalarString(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case bool:
		if v {
			return "true"
		}
		return "false"
	case json.Number:
		return pyNumber(v)
	case nil:
		return "null"
	}
	encoded, _ := marshal(v)
	return string(encoded)
}

// pyNumber writes a JSON number as Python prints the value json.loads
// reads from it: an integer as it is, anything else as a float.
func pyNumber(n json.Number) string {
	s := string(n)
	if !strings.ContainsAny(s, ".eE") {
		return s
	}
	f, err := n.Float64()
	if err != nil {
		return s
	}
	return pyFloat(f)
}

// pyFloat writes f as Python's repr does: the shortest digits that read
// back as f, in positional notation when the exponent is from -4 to 15
// and with ".0" on a whole number, and in scientific notation otherwise.
func pyFloat(f float64) string {
	e := strconv.FormatFloat(f, 'e', -1, 64)
	mantissa, expText, _ := strings.Cut(e, "e")
	exp, _ := strconv.Atoi(expText)
	sign := ""
	if strings.HasPrefix(mantissa, "-") {
		sign, mantissa = "-", mantissa[1:]
	}
	digits := strings.Replace(mantissa, ".", "", 1)
	if exp < -4 || exp >= 16 {
		out := digits[:1]
		if len(digits) > 1 {
			out += "." + digits[1:]
		}
		expSign := "+"
		if exp < 0 {
			expSign, exp = "-", -exp
		}
		return fmt.Sprintf("%s%se%s%02d", sign, out, expSign, exp)
	}
	if exp < 0 {
		return sign + "0." + strings.Repeat("0", -exp-1) + digits
	}
	if len(digits) <= exp+1 {
		return sign + digits + strings.Repeat("0", exp+1-len(digits)) + ".0"
	}
	return sign + digits[:exp+1] + "." + digits[exp+1:]
}

// simpleString writes a value in OpenAPI's simple style, which header
// parameters use: arrays joined with commas, and objects as key,value
// pairs, or key=value pairs when exploded.
func simpleString(v any, explode bool) string {
	switch v := v.(type) {
	case *object:
		var parts []string
		for _, k := range v.keyList() {
			if explode {
				parts = append(parts, k+"="+scalarString(v.get(k)))
			} else {
				parts = append(parts, k, scalarString(v.get(k)))
			}
		}
		return strings.Join(parts, ",")
	case []any:
		var parts []string
		for _, item := range v {
			if nested, ok := item.([]any); ok {
				for _, n := range nested {
					parts = append(parts, scalarString(n))
				}
				continue
			}
			parts = append(parts, scalarString(item))
		}
		return strings.Join(parts, ",")
	}
	return scalarString(v)
}

// maxPathDecodings bounds how many layers of percent-encoding a path value
// is decoded through when checking it for dot segments.
const maxPathDecodings = 32

var errDotSegment = errors.New("cannot contain dot segments")

// encodePathScalar percent-encodes one path value, "." included, after
// refusing a value that is, or decodes to, a dot segment, so that a
// server that decodes the path cannot be led to another one.
func encodePathScalar(name string, v any) (string, error) {
	serialized := scalarString(v)
	decoded := serialized
	for i := 0; ; i++ {
		if i == maxPathDecodings {
			return "", fmt.Errorf("Path parameter '%s' has too many encoding layers", name) //nolint:staticcheck // Python FastMCP returns this wording to clients.
		}
		for _, part := range strings.Split(strings.ReplaceAll(decoded, `\`, "/"), "/") {
			if part == "." || part == ".." {
				return "", fmt.Errorf("Path parameter '%s' %w", name, errDotSegment) //nolint:staticcheck // Python FastMCP returns this wording to clients.
			}
		}
		expanded := pyUnquote(decoded)
		if expanded == decoded {
			break
		}
		decoded = expanded
	}
	return strings.ReplaceAll(quote(serialized, ""), ".", "%2E"), nil
}

// pathSegment writes a path value in the simple style, encoding each item
// on its own so that the style's separators stay literal.
func pathSegment(name string, v any, explode bool) (string, error) {
	switch v := v.(type) {
	case *object:
		var parts []string
		for _, k := range v.keyList() {
			ek, err := encodePathScalar(name, k)
			if err != nil {
				return "", err
			}
			ev, err := encodePathScalar(name, v.get(k))
			if err != nil {
				return "", err
			}
			if explode {
				parts = append(parts, ek+"="+ev)
			} else {
				parts = append(parts, ek+","+ev)
			}
		}
		return strings.Join(parts, ","), nil
	case []any:
		var parts []string
		for _, item := range v {
			items := []any{item}
			if nested, ok := item.([]any); ok {
				items = nested
			}
			for _, it := range items {
				e, err := encodePathScalar(name, it)
				if err != nil {
					return "", err
				}
				parts = append(parts, e)
			}
		}
		return strings.Join(parts, ","), nil
	}
	return encodePathScalar(name, v)
}

// restyle turns a simple-style path segment into the label or matrix
// style.
func restyle(name string, v any, segment, style string, explode bool) (string, error) {
	if style == "label" {
		if explode {
			segment = strings.ReplaceAll(segment, ",", ".")
		}
		segment = "." + segment
		if strings.Trim(segment, ".") == "" {
			return "", fmt.Errorf("Path parameter '%s' cannot serialize to a dot segment", name) //nolint:staticcheck // Python FastMCP returns this wording to clients.
		}
		return segment, nil
	}
	_, isObject := v.(*object)
	if explode && isObject {
		return ";" + strings.ReplaceAll(segment, ",", ";"), nil
	}
	prefix := ";" + quote(name, "") + "="
	if _, isList := v.([]any); explode && isList {
		return prefix + strings.ReplaceAll(segment, ",", prefix), nil
	}
	return prefix + segment, nil
}

// styleDelimiters join a value that is not exploded, by style.
var styleDelimiters = map[string]string{"form": ",", "spaceDelimited": " ", "pipeDelimited": "|"}

// serializeQuery writes the query parameters in their OpenAPI styles: a
// list repeats the name when exploded and is joined by the style's
// delimiter when not, and an object gives each property its own name, in
// brackets for deepObject, or is joined as key,value pairs.
func serializeQuery(r *route, query *object) []queryPair {
	var out []queryPair
	add := func(name string, v any) {
		if list, ok := v.([]any); ok {
			for _, item := range list {
				out = append(out, queryPair{name, scalarString(item)})
			}
			return
		}
		out = append(out, queryPair{name, scalarString(v)})
	}
	for _, key := range query.keyList() {
		value := query.get(key)
		p := r.param("query", key)
		if p == nil {
			add(key, value)
			continue
		}
		style := cmp.Or(p.style, "form")
		explode := true
		if p.explode != nil {
			explode = *p.explode
		} else if _, isList := value.([]any); isList && (style == "pipeDelimited" || style == "spaceDelimited") {
			explode = false
		}
		delimiter, ok := styleDelimiters[style]
		if !ok {
			delimiter = ","
		}
		switch v := value.(type) {
		case *object:
			if explode {
				for _, k := range v.keyList() {
					name := k
					if p.style == "deepObject" {
						name = key + "[" + k + "]"
					}
					out = append(out, queryPair{name, scalarString(v.get(k))})
				}
			} else if v.len() > 0 {
				var parts []string
				for _, k := range v.keyList() {
					parts = append(parts, k, scalarString(v.get(k)))
				}
				add(key, strings.Join(parts, delimiter))
			}
		case []any:
			if explode {
				add(key, v)
			} else if len(v) > 0 {
				var parts []string
				for _, item := range v {
					parts = append(parts, scalarString(item))
				}
				add(key, strings.Join(parts, delimiter))
			}
		default:
			add(key, v)
		}
	}
	return out
}

// cookieSafe are the characters a cookie value keeps as they are; every
// other one is percent-encoded, so that a ";" in an argument cannot add a
// cookie the operation does not declare.
const cookieSafe = "!#$&'()*+-./:<=>?@[]^_`{|}~"

// serializeCookies writes the cookie parameters in the form style, where
// explode defaults to true: an exploded array repeats the name and an
// exploded object names each property.
func serializeCookies(r *route, cookies *object) ([][2]string, error) {
	var out [][2]string
	for _, name := range cookies.keyList() {
		value := cookies.get(name)
		explode := true
		if p := r.param("cookie", name); p != nil && p.explode != nil {
			explode = *p.explode
		}
		switch v := value.(type) {
		case *object:
			var parts []string
			for _, k := range v.keyList() {
				item, err := cookieScalar(name, v.get(k))
				if err != nil {
					return nil, err
				}
				if explode {
					out = append(out, [2]string{quote(k, strings.ReplaceAll(cookieSafe, "=", "")), item})
				} else {
					parts = append(parts, cookieJoined(quote(k, cookieSafe)), cookieJoined(item))
				}
			}
			if !explode && len(parts) > 0 {
				out = append(out, [2]string{name, strings.Join(parts, ",")})
			}
		case []any:
			var parts []string
			for _, item := range v {
				s, err := cookieScalar(name, item)
				if err != nil {
					return nil, err
				}
				if explode {
					out = append(out, [2]string{name, s})
				} else {
					parts = append(parts, cookieJoined(s))
				}
			}
			if !explode && len(parts) > 0 {
				out = append(out, [2]string{name, strings.Join(parts, ",")})
			}
		default:
			out = append(out, [2]string{name, quote(scalarString(v), cookieSafe)})
		}
	}
	return out, nil
}

func cookieScalar(name string, v any) (string, error) {
	switch v.(type) {
	case *object:
		return "", fmt.Errorf("Cookie parameter '%s' contains a nested dict; cookie form serialization supports only scalar values", name) //nolint:staticcheck // Python FastMCP returns this wording to clients.
	case []any:
		return "", fmt.Errorf("Cookie parameter '%s' contains a nested list; cookie form serialization supports only scalar values", name) //nolint:staticcheck // Python FastMCP returns this wording to clients.
	}
	return quote(scalarString(v), cookieSafe), nil
}

// cookieJoined encodes the "," and "=" that separate the items of a
// cookie that is not exploded.
func cookieJoined(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, ",", "%2C"), "=", "%3D")
}

// quote percent-encodes s as Python's urllib.parse.quote does: letters,
// digits, "_.-~", and the characters of safe stay as they are.
func quote(s, safe string) string {
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			strings.IndexByte("_.-~", c) >= 0 || strings.IndexByte(safe, c) >= 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// pyUnquote decodes %XX sequences as Python's urllib.parse.unquote does,
// leaving a "%" that does not start one, and replacing bytes that are not
// UTF-8.
func pyUnquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b []byte
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			n, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			b = append(b, byte(n))
			i += 2
			continue
		}
		b = append(b, s[i])
	}
	return strings.ToValidUTF8(string(b), string(utf8.RuneError))
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// pyDumps writes a JSON value as Python's json.dumps does: ", " and ": "
// as separators, and, when ascii is true, as it is by default, every
// character outside ASCII escaped.
func pyDumps(v any, ascii bool) string {
	var b strings.Builder
	writePy(&b, v, ascii)
	return b.String()
}

func writePy(b *strings.Builder, v any, ascii bool) {
	switch v := v.(type) {
	case *object:
		b.WriteByte('{')
		for i, k := range v.keyList() {
			if i > 0 {
				b.WriteString(", ")
			}
			writePyString(b, k, ascii)
			b.WriteString(": ")
			writePy(b, v.get(k), ascii)
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				b.WriteString(", ")
			}
			writePy(b, item, ascii)
		}
		b.WriteByte(']')
	case string:
		writePyString(b, v, ascii)
	case json.Number:
		b.WriteString(pyNumber(v))
	case bool:
		b.WriteString(strconv.FormatBool(v))
	case nil:
		b.WriteString("null")
	}
}

func writePyString(b *strings.Builder, s string, ascii bool) {
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r < 0x20 || ascii && r > 0x7f && r < 0x10000:
			fmt.Fprintf(b, `\u%04x`, r)
		case ascii && r >= 0x10000:
			r -= 0x10000
			fmt.Fprintf(b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
}
