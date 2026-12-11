package openapi

import (
	"strings"
	"testing"
)

func TestInvalidOrderedJSON(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`[1,x]`, `{x:1}`, `{"x":x}`, `true null`, strings.Repeat("[", maxDepth+1)} {
		if _, err := decode([]byte(raw)); err == nil {
			t.Errorf("accepted invalid JSON %q", raw)
		}
	}
	if _, err := objectOf("unsupported", func() {}).MarshalJSON(); err == nil {
		t.Error("marshaled an unsupported value")
	}
}

func TestSchemaValueEquality(t *testing.T) {
	t.Parallel()
	tests := []struct {
		a, b string
		want bool
	}{
		{`{"a":1,"b":[2]}`, `{"b":[2],"a":1.0}`, true},
		{`{"a":1}`, `{}`, false},
		{`{"a":1}`, `{"b":1}`, false},
		{`[1]`, `1`, false},
		{`[1]`, `[2]`, false},
		{`1`, `"1"`, false},
		{`1.5`, `15e-1`, true},
		{`1.000`, `1`, true},
		{`-0`, `0`, true},
		{`9007199254740992.0`, `9007199254740993`, false},
		{`9007199254740992`, `1e999`, false},
		{`{"maximum":9007199254740992}`, `{"maximum":9007199254740993}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.a+" equals "+tc.b, func(t *testing.T) {
			t.Parallel()
			if got := equal(readValue(t, tc.a), readValue(t, tc.b)); got != tc.want {
				t.Errorf("equal = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestDocumentValueTruth(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`"a"`, `1`, `[false]`, `{"a":0}`} {
		if !truthy(readValue(t, raw)) {
			t.Errorf("%s is false", raw)
		}
	}
	var absent *object
	if absent.has("a") {
		t.Fatal("found a property on an absent object")
	}
}
