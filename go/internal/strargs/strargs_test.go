package strargs_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/internal/strargs"
)

type Paging struct {
	Page int `json:"page,omitempty" jsonschema:"Page number"`
}

type tone string

type reviewArgs struct {
	Topic  string    `json:"topic" jsonschema:"What to review"`
	Depth  int       `json:"depth,omitempty" jsonschema:"1 to 3"`
	Tone   tone      `json:"tone" default:"friendly"`
	Since  time.Time `json:"since,omitzero"`
	Until  *time.Time
	Labels []string `json:"labels,omitempty"`
	Note   *string  `json:"note,omitempty"`
	Count  int      `json:",omitempty" default:"5"`
	Ignore string   `json:"-"`
	hidden string   //nolint:unused // present to show that unexported fields are skipped
	Paging
}

func TestFields(t *testing.T) {
	t.Parallel()
	got, err := strargs.Fields[reviewArgs]()
	if err != nil {
		t.Fatal(err)
	}

	want := []strargs.Field{
		{Name: "topic", Description: "What to review", Required: true, Index: []int{0}},
		{Name: "depth", Description: "1 to 3", Index: []int{1}},
		{Name: "tone", Index: []int{2}},
		{Name: "since", Index: []int{3}},
		{Name: "Until", Required: true, Index: []int{4}},
		{Name: "labels", Index: []int{5}},
		{Name: "note", Index: []int{6}},
		{Name: "Count", Index: []int{7}},
		{Name: "page", Description: "Page number", Index: []int{10, 0}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func timeOf(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func ptr[T any](v T) *T { return &v }

func TestDecode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		values map[string]string
		want   reviewArgs
	}{
		{
			"required only, with defaults",
			map[string]string{"topic": "notes", "Until": "2026-01-02T03:04:05Z"},
			reviewArgs{Topic: "notes", Tone: "friendly", Count: 5, Until: ptr(timeOf(t, "2026-01-02T03:04:05Z"))},
		},
		{
			"every field",
			map[string]string{
				"topic":  `"quoted" stays as is`,
				"depth":  "2",
				"tone":   "stern",
				"since":  "2026-01-01T00:00:00Z",
				"Until":  "2026-01-02T03:04:05Z",
				"labels": `["a","b"]`,
				"note":   "a note",
				"Count":  "7",
				"page":   "3",
				"extra":  "ignored",
			},
			reviewArgs{
				Topic:  `"quoted" stays as is`,
				Depth:  2,
				Tone:   "stern",
				Since:  timeOf(t, "2026-01-01T00:00:00Z"),
				Until:  ptr(timeOf(t, "2026-01-02T03:04:05Z")),
				Labels: []string{"a", "b"},
				Note:   ptr("a note"),
				Count:  7,
				Paging: Paging{Page: 3},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := strargs.Decode[reviewArgs](tc.values)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

func TestDecodeRejectsBadValues(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		values map[string]string
		want   string
	}{
		{
			"missing required arguments",
			map[string]string{},
			`invalid arguments: "topic", "Until" are required`,
		},
		{
			"missing required argument",
			map[string]string{"topic": "t"},
			`invalid arguments: "Until" is required`,
		},
		{
			"value that is not JSON",
			map[string]string{"topic": "t", "Until": "2026-01-02T03:04:05Z", "depth": "two"},
			`invalid arguments: "depth" must be an integer, not "two"`,
		},
		{
			"value of the wrong JSON type",
			map[string]string{"topic": "t", "Until": "2026-01-02T03:04:05Z", "labels": `"a"`},
			`invalid arguments: "labels" must be a JSON array, not "\"a\""`,
		},
		{
			"bad time",
			map[string]string{"topic": "t", "Until": "yesterday"},
			`invalid arguments: "Until": parsing time "yesterday" as "2006-01-02T15:04:05Z07:00": cannot parse "yesterday" as "2006"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := strargs.Decode[reviewArgs](tc.values)
			if err == nil || err.Error() != tc.want {
				t.Errorf("got error %v, want %q", err, tc.want)
			}
		})
	}
}

type kindArgs struct {
	Level   int8              `json:"level,omitempty"`
	Size    uint              `json:"size,omitempty"`
	Port    uint16            `json:"port,omitempty"`
	Ratio   float64           `json:"ratio,omitempty"`
	Verbose *bool             `json:"verbose,omitempty"`
	Tags    map[string]string `json:"tags,omitempty"`
	Page    Paging            `json:"page,omitzero"`
	Extra   any               `json:"extra,omitempty"`
}

func TestDecodeNamesTheExpectedType(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, value, want string
	}{
		{"level", "300", `invalid arguments: "level" must be an integer from -128 to 127, not "300"`},
		{"size", "-1", `invalid arguments: "size" must be an integer of at least 0, not "-1"`},
		{"port", "lots", `invalid arguments: "port" must be an integer from 0 to 65535, not "lots"`},
		{"ratio", "half", `invalid arguments: "ratio" must be a number, not "half"`},
		{"verbose", "yes", `invalid arguments: "verbose" must be true or false, not "yes"`},
		{"tags", "a=b", `invalid arguments: "tags" must be a JSON object, not "a=b"`},
		{"page", "[]", `invalid arguments: "page" must be a JSON object, not "[]"`},
		{"extra", "{", `invalid arguments: "extra" must be JSON, not "{"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := strargs.Decode[kindArgs](map[string]string{tc.name: tc.value})
			if err == nil || err.Error() != tc.want {
				t.Errorf("got error %v, want %q", err, tc.want)
			}
		})
	}
}

type badDefault struct {
	Depth int `json:"depth" default:"deep"`
}

type embeddedPointer struct {
	*Paging
}

func TestRejectsBadTypes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		fields func() ([]strargs.Field, error)
		decode func() error
		want   string
	}{
		{
			"not a struct",
			strargs.Fields[map[string]string],
			func() error { _, err := strargs.Decode[map[string]string](nil); return err },
			"arguments type map[string]string is not a struct",
		},
		{
			"default that does not decode",
			strargs.Fields[badDefault],
			func() error { _, err := strargs.Decode[badDefault](nil); return err },
			`field badDefault.Depth: default "deep": invalid character 'd' looking for beginning of value`,
		},
		{
			"embedded pointer",
			strargs.Fields[embeddedPointer],
			func() error { _, err := strargs.Decode[embeddedPointer](nil); return err },
			"field embeddedPointer.Paging: an embedded pointer is not supported",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := tc.fields(); err == nil || err.Error() != tc.want {
				t.Errorf("Fields: got error %v, want %q", err, tc.want)
			}
			if err := tc.decode(); err == nil || err.Error() != tc.want {
				t.Errorf("Decode: got error %v, want %q", err, tc.want)
			}
		})
	}
}
