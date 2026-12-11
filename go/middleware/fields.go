package middleware

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// A field is one key and value of a log message.
type field struct {
	key   string
	value any
}

// formatText renders fields as key=value pairs separated by spaces, the
// form of Python FastMCP's LoggingMiddleware.
func formatText(fields []field) string {
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = fmt.Sprintf("%s=%v", f.key, f.value)
	}
	return strings.Join(parts, " ")
}

// formatJSON renders fields as one JSON object, in order, with the
// separators Python's json.dumps uses, the form of Python FastMCP's
// StructuredLoggingMiddleware.
func formatJSON(fields []field) string {
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = jsonString(f.key) + ": " + jsonString(f.value)
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// jsonString encodes v as JSON without escaping HTML characters. The
// values are strings and numbers, which always encode.
func jsonString(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}
