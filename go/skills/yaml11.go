package skills

import (
	"errors"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Python FastMCP parses SKILL.md with PyYAML's SafeLoader, which follows
// YAML 1.1: "yes" is a boolean, "1:30" is the integer 90, "1e3" is a
// string, and "2024-01-01" is a date. yaml.v3 follows YAML 1.2, so the
// structure comes from yaml.v3 and plain scalars are resolved here with
// PyYAML's rules. Without this, a frontmatter that Python rejects would be
// accepted here, and the reverse.

var errNotJSON = errors.New("frontmatter must contain only finite JSON values")

// plainResolvers are PyYAML's implicit resolvers from resolver.py, in the
// order PyYAML tries them.
var plainResolvers = []struct {
	tag     string
	pattern *regexp.Regexp
}{
	{"!!bool", regexp.MustCompile(`^(?:yes|Yes|YES|no|No|NO|true|True|TRUE|false|False|FALSE|on|On|ON|off|Off|OFF)$`)},
	{"!!float", regexp.MustCompile(`^(?:[-+]?(?:[0-9][0-9_]*)\.[0-9_]*(?:[eE][-+][0-9]+)?|\.[0-9][0-9_]*(?:[eE][-+][0-9]+)?|[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+\.[0-9_]*|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$`)},
	{"!!int", regexp.MustCompile(`^(?:[-+]?0b[0-1_]+|[-+]?0[0-7_]+|[-+]?(?:0|[1-9][0-9_]*)|[-+]?0x[0-9a-fA-F_]+|[-+]?[1-9][0-9_]*(?::[0-5]?[0-9])+)$`)},
	{"!!merge", regexp.MustCompile(`^<<$`)},
	{"!!null", regexp.MustCompile(`^(?:~|null|Null|NULL|)$`)},
	{"!!timestamp", regexp.MustCompile(`^(?:[0-9]{4}-[0-9]{2}-[0-9]{2}|[0-9]{4}-[0-9]{1,2}-[0-9]{1,2}(?:[Tt]|[ \t]+)[0-9]{1,2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]*)?(?:[ \t]*(?:Z|[-+][0-9]{1,2}(?::[0-9]{2})?))?)$`)},
	{"!!value", regexp.MustCompile(`^=$`)},
}

var yamlBools = map[string]bool{"yes": true, "no": false, "true": true, "false": false, "on": true, "off": false}

const presentationStyles = yaml.TaggedStyle | yaml.DoubleQuotedStyle | yaml.SingleQuotedStyle | yaml.LiteralStyle | yaml.FoldedStyle

// resolvePlain returns the tag PyYAML gives an untagged plain scalar.
func resolvePlain(value string) string {
	for _, r := range plainResolvers {
		if r.pattern.MatchString(value) {
			return r.tag
		}
	}
	return "!!str"
}

// convertNode turns a parsed YAML node into JSON values: strings, bools,
// json.Number, nil, []any, and map[string]any.
func convertNode(n *yaml.Node) (any, error) {
	switch n.Kind {
	case yaml.DocumentNode:
		return convertNode(n.Content[0])
	case yaml.AliasNode:
		// Aliases let a few bytes expand into an arbitrarily large document.
		return nil, errors.New("frontmatter must not use YAML aliases")
	case yaml.MappingNode:
		return convertMapping(n)
	case yaml.SequenceNode:
		return convertSequence(n)
	case yaml.ScalarNode:
		return convertScalar(n)
	}
	// An empty document, which PyYAML loads as None.
	return nil, nil
}

func convertMapping(n *yaml.Node) (any, error) {
	if n.ShortTag() != "!!map" {
		return nil, errNotJSON
	}
	out := make(map[string]any, len(n.Content)/2)
	for i := 0; i < len(n.Content); i += 2 {
		key, err := convertNode(n.Content[i])
		if err != nil {
			return nil, err
		}
		name, ok := key.(string)
		if !ok {
			return nil, errors.New("frontmatter mapping keys must be strings")
		}
		if _, dup := out[name]; dup {
			return nil, errors.New("duplicate frontmatter key: " + name)
		}
		value, err := convertNode(n.Content[i+1])
		if err != nil {
			return nil, err
		}
		out[name] = value
	}
	return out, nil
}

func convertSequence(n *yaml.Node) (any, error) {
	if n.ShortTag() != "!!seq" {
		return nil, errNotJSON
	}
	out := make([]any, 0, len(n.Content))
	for _, item := range n.Content {
		value, err := convertNode(item)
		if err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, nil
}

func convertScalar(n *yaml.Node) (any, error) {
	tag := n.ShortTag()
	if n.Style&presentationStyles == 0 {
		tag = resolvePlain(n.Value)
	}
	switch tag {
	case "!!str":
		return n.Value, nil
	case "!!null":
		return nil, nil
	case "!!bool":
		value, ok := yamlBools[strings.ToLower(n.Value)]
		if !ok {
			return nil, errors.New("frontmatter has an invalid boolean: " + n.Value)
		}
		return value, nil
	case "!!int":
		return constructInt(n.Value)
	case "!!float":
		return constructFloat(n.Value)
	}
	// Timestamps, binary, sets, and unknown tags have no JSON form.
	return nil, errNotJSON
}

// splitSign removes underscores and a leading sign, as PyYAML's
// constructors do.
func splitSign(value string) (negative bool, digits string) {
	digits = strings.ReplaceAll(value, "_", "")
	negative = strings.HasPrefix(digits, "-")
	return negative, strings.TrimLeft(digits, "+-")
}

// constructInt follows PyYAML's construct_yaml_int, and returns the integer
// as a json.Number so integers of any size survive.
func constructInt(value string) (any, error) {
	negative, digits := splitSign(value)
	n := new(big.Int)
	ok := true
	switch {
	case strings.HasPrefix(digits, "0b"):
		_, ok = n.SetString(digits[2:], 2)
	case strings.HasPrefix(digits, "0x"):
		_, ok = n.SetString(digits[2:], 16)
	case strings.HasPrefix(digits, "0"):
		_, ok = n.SetString(digits, 8)
	case strings.Contains(digits, ":"):
		for part := range strings.SplitSeq(digits, ":") {
			d, partOK := new(big.Int).SetString(part, 10)
			if !partOK {
				ok = false
				break
			}
			n.Mul(n, big.NewInt(60)).Add(n, d)
		}
	default:
		_, ok = n.SetString(digits, 10)
	}
	if !ok {
		return nil, errors.New("frontmatter has an invalid integer: " + value)
	}
	if negative {
		n.Neg(n)
	}
	return jsonNumber(n.String()), nil
}

// constructFloat follows PyYAML's construct_yaml_float. Python rejects
// infinity and NaN in frontmatter, so they are errors here.
func constructFloat(value string) (any, error) {
	negative, digits := splitSign(strings.ToLower(value))
	var f float64
	var err error
	for part := range strings.SplitSeq(digits, ":") {
		var p float64
		p, err = strconv.ParseFloat(part, 64)
		f = f*60 + p
		if err != nil {
			break
		}
	}
	if negative {
		f = -f
	}
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return nil, errNotJSON
	}
	return jsonNumber(pyFloatRepr(f)), nil
}

// pyFloatRepr formats f the way Python's repr does, so frontmatter numbers
// reach the wire as Python FastMCP writes them: 1.0 stays "1.0", and 1e16
// is "1e+16".
func pyFloatRepr(f float64) string {
	sign := ""
	if math.Signbit(f) {
		sign = "-"
	}
	mantissa, exponent, _ := strings.Cut(strconv.FormatFloat(math.Abs(f), 'e', -1, 64), "e")
	exp, _ := strconv.Atoi(exponent)
	digits := strings.Replace(mantissa, ".", "", 1)
	point := exp + 1
	switch {
	case point <= -4 || point > 16:
		return sign + mantissa + "e" + exponentString(exp)
	case point <= 0:
		return sign + "0." + strings.Repeat("0", -point) + digits
	case point >= len(digits):
		return sign + digits + strings.Repeat("0", point-len(digits)) + ".0"
	}
	return sign + digits[:point] + "." + digits[point:]
}

func exponentString(exp int) string {
	sign := "+"
	if exp < 0 {
		sign = "-"
	}
	abs := strconv.Itoa(max(exp, -exp))
	if len(abs) < 2 {
		abs = "0" + abs
	}
	return sign + abs
}
