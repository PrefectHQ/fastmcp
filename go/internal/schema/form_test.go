package schema_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/internal/schema"
)

type form struct {
	Priority string   `json:"priority" enum:"low,high" enumtitles:"Low priority,High priority"`
	Color    string   `json:"color" enum:"red,blue"`
	Tags     []string `json:"tags" enum:"a,b,c" minitems:"1" maxitems:"2"`
	Labels   []string `json:"labels,omitempty" enum:"x,y" enumtitles:"The x,The y"`
	Email    string   `json:"email" format:"email" minlength:"3" maxlength:"40"`
	Age      int      `json:"age" minimum:"0" maximum:"150"`
	Score    float64  `json:"score,omitempty" minimum:"0.5"`
}

func TestForFormMatchesGolden(t *testing.T) {
	t.Parallel()

	s, err := schema.ForForm[form]()
	if err != nil {
		t.Fatal(err)
	}

	assertGolden(t, "form", s.JSON())
	if !s.IsFlat() {
		t.Error("the form is not flat")
	}
}

func TestForFormValidatesAnswers(t *testing.T) {
	t.Parallel()
	const base = `"priority":"low","color":"red","email":"a@b.c","age":3`
	cases := []struct {
		name, answer, want string
	}{
		{"valid", `{` + base + `,"tags":["a"]}`, ""},
		{"too few selections", `{` + base + `,"tags":[]}`, "tags"},
		{"too many selections", `{` + base + `,"tags":["a","b","c"]}`, "tags"},
		{"selection outside the set", `{` + base + `,"tags":["z"]}`, "tags"},
		{"title is not a value", `{"priority":"Low priority","color":"red","email":"a@b.c","age":3,"tags":["a"]}`, "priority"},
		{"titled selection outside the set", `{` + base + `,"tags":["a"],"labels":["z"]}`, "labels"},
		{"too short", `{"priority":"low","color":"red","email":"ab","age":3,"tags":["a"]}`, "email"},
		{"below the minimum", `{"priority":"low","color":"red","email":"a@b.c","age":-1,"tags":["a"]}`, "age"},
	}
	s, err := schema.ForForm[form]()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := s.Apply(json.RawMessage(tc.answer))
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("got error %v, want one that names %q", err, tc.want)
			}
		})
	}
}

type multiOfNumbers struct {
	Levels []int `json:"levels" enum:"1,2"`
}

type listOfStrings struct {
	Names []string `json:"names"`
}

func TestIsFlatRefusesListsThatAreNotChoices(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		build func() (*schema.Schema, error)
	}{
		{"list of free strings", schema.ForForm[listOfStrings]},
		{"list of numbers from a set", schema.ForForm[multiOfNumbers]},
		{"list that may be null", schema.For[form]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, err := tc.build()
			if err != nil {
				t.Fatal(err)
			}
			if s.IsFlat() {
				t.Error("IsFlat() = true")
			}
		})
	}
}

type titlesWithoutEnum struct {
	A string `json:"a" enumtitles:"A"`
}

type titlesCountDiffers struct {
	A string `json:"a" enum:"x,y" enumtitles:"X"`
}

type titledNumbers struct {
	A int `json:"a" enum:"1,2" enumtitles:"One,Two"`
}

type badEnumItem struct {
	A []int `json:"a" enum:"1,two"`
}

type formatOnNumber struct {
	A int `json:"a" format:"email"`
}

type minimumOnString struct {
	A string `json:"a" minimum:"1"`
}

type minItemsOnString struct {
	A string `json:"a" minitems:"1"`
}

type badMinimum struct {
	A int `json:"a" minimum:"low"`
}

type badMaxLength struct {
	A string `json:"a" maxlength:"long"`
}

func TestForRejectsBadFormTags(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		build func() (*schema.Schema, error)
		want  string
	}{
		{"titles without values", schema.ForForm[titlesWithoutEnum], "field titlesWithoutEnum.A: enumtitles needs an enum tag"},
		{"title count differs", schema.ForForm[titlesCountDiffers], "field titlesCountDiffers.A: enumtitles has 1 titles for 2 enum values"},
		{"titles on numbers", schema.ForForm[titledNumbers], "field titledNumbers.A: enumtitles needs string values"},
		{"bad value in a list", schema.ForForm[badEnumItem], `field badEnumItem.A: enum value "two": invalid character 'w' in literal true (expecting 'r')`},
		{"format on a number", schema.For[formatOnNumber], "field formatOnNumber.A: format needs a property of type string"},
		{"minimum on a string", schema.For[minimumOnString], "field minimumOnString.A: minimum needs a property of type integer or number"},
		{"minitems on a string", schema.For[minItemsOnString], "field minItemsOnString.A: minitems needs a property of type array"},
		{"minimum that is not a number", schema.For[badMinimum], `field badMinimum.A: minimum "low": strconv.ParseFloat: parsing "low": invalid syntax`},
		{"maxlength that is not a number", schema.For[badMaxLength], `field badMaxLength.A: maxlength "long": strconv.Atoi: parsing "long": invalid syntax`},
		{"unsupported type", schema.ForForm[unsupported], "For[schema_test.unsupported](): type chan int is unsupported by jsonschema"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := tc.build()
			if err == nil || err.Error() != tc.want {
				t.Errorf("got error %v, want %q", err, tc.want)
			}
		})
	}
}

type formUUID struct {
	ID string `json:"id" format:"uuid"`
}

type formMinAboveMax struct {
	N int `json:"n" minimum:"10" maximum:"1"`
}

type formLengthsInverted struct {
	S string `json:"s" minlength:"5" maxlength:"2"`
}

type formNegativeLength struct {
	S string `json:"s" minlength:"-1"`
}

type formItemsInverted struct {
	L []string `json:"l" enum:"a,b" minitems:"2" maxitems:"1"`
}

type formNegativeItems struct {
	L []string `json:"l" enum:"a,b" minitems:"-1"`
}

type formIntEnum struct {
	N int `json:"n" enum:"1,2"`
}

func TestForFormRefusesFormsTheProtocolForbids(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		build func() (*schema.Schema, error)
		want  string
	}{
		{"format outside the four", schema.ForForm[formUUID], `property "id" has format "uuid"; a form allows only email, uri, date, and date-time`},
		{"minimum above maximum", schema.ForForm[formMinAboveMax], `property "n" has minimum 10 above maximum 1`},
		{"minlength above maxlength", schema.ForForm[formLengthsInverted], `property "s" has minLength 5 above maxLength 2`},
		{"negative minlength", schema.ForForm[formNegativeLength], `property "s" has a negative minLength`},
		{"negative minitems", schema.ForForm[formNegativeItems], `property "l" has a negative minItems`},
		{"minitems above maxitems", schema.ForForm[formItemsInverted], `property "l" has minItems 2 above maxItems 1`},
		{"enum on a number", schema.ForForm[formIntEnum], `property "n" has an enum but is not a string; a form allows enums of strings only`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := tc.build()
			if err == nil || err.Error() != tc.want {
				t.Errorf("got error %v, want %q", err, tc.want)
			}
		})
	}
}

func TestForAllowsAnyFormat(t *testing.T) {
	t.Parallel()
	if _, err := schema.For[formUUID](); err != nil {
		t.Fatal(err)
	}
}
