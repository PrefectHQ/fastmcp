package schema

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// describe rewrites a jsonschema-go validation error as a sentence that
// names the argument and says what is wrong with it, such as
// `"count" must be an integer, not a string`. A model reads these errors
// to correct its call, and the raw form names schema paths and Go-style
// values instead of arguments.
//
// jsonschema-go reports validation failures only as text: one
// "validating <schema path>: " prefix for each schema it descended
// through, then a message that starts with the failing keyword. describe
// parses that text. A message for a keyword it does not recognize keeps
// its original wording after the argument's name.
func describe(err error) error {
	paths, message := splitValidation(err.Error())
	name := argumentName(paths)
	if sentence, ok := describeKeyword(name, message); ok {
		return errors.New(sentence)
	}
	if name == "" {
		return errors.New(message)
	}
	return fmt.Errorf("%q: %s", name, message)
}

// splitValidation separates the schema paths of the "validating" prefixes
// from the message that follows them.
func splitValidation(text string) (paths []string, message string) {
	for {
		rest, ok := strings.CutPrefix(text, "validating ")
		if !ok {
			return paths, text
		}
		path, after, _ := strings.Cut(rest, ": ")
		paths = append(paths, path)
		text = after
	}
}

// argumentName turns the schema paths of a validation error into the
// argument's name: property names joined with dots, and "[]" for an array
// item, as in "page.size" or "ids[]".
func argumentName(paths []string) string {
	var name strings.Builder
	prev := ""
	for _, p := range paths {
		if p == "root" {
			continue
		}
		// A path that does not extend the one before it is the target of
		// a $ref, which names no property of its own.
		suffix, ok := strings.CutPrefix(p, prev)
		if !ok {
			suffix = ""
		}
		prev = p
		segments := strings.Split(suffix, "/")
		for i := 0; i < len(segments); i++ {
			switch {
			case segments[i] == "items":
				name.WriteString("[]")
			case segments[i] == "properties" && i+1 < len(segments):
				if name.Len() > 0 {
					name.WriteByte('.')
				}
				name.WriteString(unescapePointer(segments[i+1]))
				i++
			}
		}
	}
	return name.String()
}

func unescapePointer(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~1", "/"), "~0", "~")
}

// A rule rewrites the message of one keyword. pattern matches the text
// after the keyword, and sentence builds the rewrite from the subject and
// the pattern's submatches.
type rule struct {
	pattern  *regexp.Regexp
	sentence func(name, subject string, m []string) string
}

func bound(verb string) rule {
	return rule{regexp.MustCompile(` ([-+0-9.e]+)$`), func(_, subject string, m []string) string {
		f, _ := strconv.ParseFloat(m[1], 64)
		return fmt.Sprintf("%s must be %s %s", subject, verb, strconv.FormatFloat(f, 'g', -1, 64))
	}}
}

func length(verb string) rule {
	return rule{regexp.MustCompile(`, (?:fewer|more) than (\d+)$`), func(_, subject string, m []string) string {
		return fmt.Sprintf("%s must be %s %s characters long", subject, verb, m[1])
	}}
}

// rules covers the keywords a model is most likely to trip over: the ones
// that schemas built from Go types and struct tags use.
var rules = map[string]rule{
	"type": {regexp.MustCompile(`has type "(\w+)", want (?:one of )?"([\w, ]+)"$`), func(_, subject string, m []string) string {
		return fmt.Sprintf("%s must be %s, not %s", subject, typeList(m[2]), withArticle(m[1]))
	}},
	"minimum":          bound("at least"),
	"maximum":          bound("at most"),
	"exclusiveMinimum": bound("greater than"),
	"exclusiveMaximum": bound("less than"),
	"minLength":        length("at least"),
	"maxLength":        length("at most"),
	"pattern": {regexp.MustCompile(`does not match regular expression (".*")$`), func(_, subject string, m []string) string {
		return fmt.Sprintf("%s must match the regular expression %s", subject, m[1])
	}},
	"enum": {regexp.MustCompile(`does not equal any of: (.*)$`), func(_, subject string, m []string) string {
		return fmt.Sprintf("%s must be one of %s", subject, m[1])
	}},
	"required": {regexp.MustCompile(`^missing properties: \[(.*)\]$`), func(name, _ string, m []string) string {
		return names(name, m[1], "is required", "are required")
	}},
	"additionalProperties": {regexp.MustCompile(`^\[(.*)\]$`), func(name, _ string, m []string) string {
		return names(name, m[1], "is not in the schema", "are not in the schema")
	}},
}

// unknownKeyword is the rule for a keyword not in rules. Its pattern
// matches nothing, so the message keeps its original wording.
var unknownKeyword = rule{pattern: regexp.MustCompile(`[^\s\S]`)}

// describeKeyword returns the sentence for a message from one of the
// keywords in rules, and false for any other message.
func describeKeyword(name, message string) (string, bool) {
	keyword, detail, _ := strings.Cut(message, ": ")
	// The message for additionalProperties alone has no keyword prefix.
	if rest, ok := strings.CutPrefix(message, "unexpected additional properties "); ok {
		keyword, detail = "additionalProperties", rest
	}
	r, ok := rules[keyword]
	if !ok {
		r = unknownKeyword
	}
	m := r.pattern.FindStringSubmatch(detail)
	if m == nil {
		return "", false
	}
	subject := strconv.Quote(name)
	if name == "" {
		subject = "the arguments"
	}
	return r.sentence(name, subject, m), true
}

// names lists the properties of a %q-formatted list, under the object at
// parent, sorted so that the text does not depend on map order.
func names(parent, quoted, one, many string) string {
	var list []string
	for quoted != "" {
		q, _ := strconv.QuotedPrefix(quoted)
		n, _ := strconv.Unquote(q)
		quoted = strings.TrimPrefix(quoted[len(q):], " ")
		if parent != "" {
			n = parent + "." + n
		}
		list = append(list, strconv.Quote(n))
	}
	slices.Sort(list)
	if len(list) == 1 {
		return list[0] + " " + one
	}
	return strings.Join(list, ", ") + " " + many
}

// typeList turns "null, integer" into "null or an integer".
func typeList(types string) string {
	var out []string
	for _, t := range strings.Split(types, ", ") {
		out = append(out, withArticle(t))
	}
	return strings.Join(out, " or ")
}

func withArticle(jsonType string) string {
	switch jsonType {
	case "null":
		return "null"
	case "integer", "object", "array":
		return "an " + jsonType
	}
	return "a " + jsonType
}
