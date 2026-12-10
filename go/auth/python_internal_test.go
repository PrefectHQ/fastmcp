package auth

import (
	"encoding/json"
	"testing"
)

func TestPythonTextWritesValuesAsPythonStr(t *testing.T) {
	t.Parallel()
	cases := []struct {
		value any
		want  string
	}{
		{nil, "None"},
		{true, "True"},
		{false, "False"},
		{"text", "text"},
		{json.Number("42"), "42"},
		{json.Number("1.5"), "1.5"},
		{json.Number("3.0"), "3.0"},
		{json.Number("1e20"), "1e+20"},
		{json.Number("1.5e-7"), "1.5e-07"},
		{[]any{}, "[]"},
		{map[string]any{}, "{}"},
	}
	for _, c := range cases {
		t.Run(c.want, func(t *testing.T) {
			t.Parallel()
			if got, err := pythonText(c.value); err != nil || got != c.want {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

func TestPythonTruthyFollowsPython(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		value any
		want  bool
	}{
		{"null", nil, false},
		{"zero", json.Number("0.0"), false},
		{"number", json.Number("2"), true},
		{"empty string", "", false},
		{"string", "false", true},
		{"empty list", []any{}, false},
		{"list", []any{nil}, true},
		{"empty object", map[string]any{}, false},
		{"object", map[string]any{"a": nil}, true},
		{"float64", 1.0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := pythonTruthy(c.value); got != c.want {
				t.Fatalf("got %v", got)
			}
		})
	}
}
