package schema_test

import (
	"encoding/json"
	"testing"
)

type applyPage struct {
	Size   int    `json:"size,omitempty" default:"20"`
	Cursor string `json:"cursor,omitempty"`
}

type applyArgs struct {
	Query string    `json:"query,omitempty"`
	Limit int       `json:"limit" default:"10"`
	ID    int64     `json:"id,omitempty"`
	Big   uint64    `json:"big,omitempty"`
	Ratio float64   `json:"ratio,omitempty"`
	IDs   []int64   `json:"ids,omitempty"`
	Page  applyPage `json:"page,omitempty"`
}

func TestApplyFillsDefaults(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, in, want string
	}{
		{"missing arguments", ``, `{"limit":10,"page":{"size":20}}`},
		{"null arguments", `null`, `{"limit":10,"page":{"size":20}}`},
		{"empty object", `{}`, `{"limit":10,"page":{"size":20}}`},
		{"given values win", `{"limit":3,"page":{"size":5}}`, `{"limit":3,"page":{"size":5}}`},
		{"nested default", `{"page":{"cursor":"c"}}`, `{"limit":10,"page":{"cursor":"c","size":20}}`},
		{"large integer", `{"id":9007199254740993}`, `{"id":9007199254740993,"limit":10,"page":{"size":20}}`},
		{"largest uint64", `{"big":18446744073709551615}`, `{"big":18446744073709551615,"limit":10,"page":{"size":20}}`},
		{"integer written as a float", `{"limit":3.0,"ids":[1e2]}`, `{"ids":[100],"limit":3,"page":{"size":20}}`},
		{"float", `{"ratio":1.5}`, `{"limit":10,"page":{"size":20},"ratio":1.5}`},
	}
	s := mustFor[applyArgs](t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := s.Apply(json.RawMessage(tc.in))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestApplyRejectsInvalidArguments(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, in, want string
	}{
		{
			"wrong type",
			`{"limit":"x"}`,
			`validating root: validating /properties/limit: type: x has type "string", want "integer"`,
		},
		{
			"unknown property",
			`{"extra":1}`,
			`validating root: unexpected additional properties ["extra"]`,
		},
		{"not JSON", `{`, `unexpected EOF`},
		{"trailing data", `{} {}`, `arguments hold more than one JSON value`},
		{"number out of range", `{"ratio":1e400}`, `strconv.ParseFloat: parsing "1e400": value out of range`},
		{"number out of range in an array", `{"ids":[1e400]}`, `strconv.ParseFloat: parsing "1e400": value out of range`},
	}
	s := mustFor[applyArgs](t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := s.Apply(json.RawMessage(tc.in))
			if err == nil || err.Error() != tc.want {
				t.Errorf("got error %v, want %q", err, tc.want)
			}
		})
	}
}
