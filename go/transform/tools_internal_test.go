package transform

import (
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestANilSchemaIsAnEmptyObject(t *testing.T) {
	t.Parallel()
	got, err := asObject(nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestToolsKeepTheArgumentOrderAndPruneUnusedDefs(t *testing.T) {
	t.Parallel()
	parent := &mcp.Tool{Name: "shape", InputSchema: json.RawMessage(`{"type":"object",` +
		`"properties":{"zeta":{"type":"integer"},"alpha":{"$ref":"#/$defs/A"},"point":{"$ref":"#/$defs/P"},` +
		`"mid":{"anyOf":[{"type":"string"},{"$ref":"#/$defs/A"}]}},` +
		`"required":["zeta","mid","alpha"],` +
		`"$defs":{"A":{"$ref":"#/$defs/B"},"B":{"type":"string"},"P":{"type":"object"},"Unused":{"type":"null"}}}`)}
	cfg := ToolConfig{Arguments: map[string]Arg{"zeta": {Name: "z"}, "point": {Hide: true}}}

	shaped, err := shape(cfg, parent)
	if err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(shaped.def.InputSchema)
	want := `{"type":"object","properties":{"z":{"type":"integer"},"alpha":{"$ref":"#/$defs/A"},` +
		`"mid":{"anyOf":[{"type":"string"},{"$ref":"#/$defs/A"}]}},` +
		`"required":["z","alpha","mid"],"additionalProperties":false,"$defs":{"A":{"$ref":"#/$defs/B"},"B":{"type":"string"}}}`
	if string(raw) != want {
		t.Fatalf("got  %s\nwant %s", raw, want)
	}
}

func TestADefThatIsMissingIsLeftOut(t *testing.T) {
	t.Parallel()
	props := map[string]any{"p": map[string]any{"$ref": "#/$defs/Gone"}}
	if got := usedDefs(props, map[string]any{"Other": true}); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestPropertiesThatAreNotAnObjectHaveNoOrder(t *testing.T) {
	t.Parallel()
	if got := propertyOrder(map[string]any{"type": "object", "properties": true}); got != nil {
		t.Fatalf("got %q", got)
	}
}
