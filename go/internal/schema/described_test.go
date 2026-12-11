package schema_test

import (
	"reflect"
	"testing"

	"github.com/prefectlabs/fastmcp-go/internal/schema"
)

// handle is a type whose properties DescribeType describes.
type handle string

const handleText = "Pass the handle back."

func init() { schema.DescribeType(reflect.TypeFor[handle](), handleText) }

type handleArgs struct {
	Plain    handle  `json:"plain"`
	Tagged   handle  `json:"tagged" jsonschema:"The workflow."`
	Repeated handle  `json:"repeated" jsonschema:"Pass the handle back."`
	Pointer  *handle `json:"pointer"`
	Skipped  handle  `json:"-"`
	Nested   struct {
		Inner handle `json:"inner"`
	} `json:"nested"`
}

func TestADescribedTypeDescribesTopLevelProperties(t *testing.T) {
	t.Parallel()
	s, err := schema.For[*handleArgs]()
	if err != nil {
		t.Fatal(err)
	}
	props := s.JSON().Properties
	got := map[string]string{}
	for name, prop := range props {
		got[name] = prop.Description
	}
	got["nested.inner"] = props["nested"].Properties["inner"].Description

	want := map[string]string{
		"plain":        handleText,
		"tagged":       "The workflow.\n\n" + handleText,
		"repeated":     handleText,
		"pointer":      "",
		"nested":       "",
		"nested.inner": "",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestADescribedTypeLeavesOtherSchemasAlone(t *testing.T) {
	t.Parallel()
	s, err := schema.For[handle]()
	if err != nil {
		t.Fatal(err)
	}
	if d := s.JSON().Description; d != "" {
		t.Fatalf("got %q", d)
	}
}
