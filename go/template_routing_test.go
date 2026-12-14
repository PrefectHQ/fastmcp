package fastmcp_test

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// saysFor returns a template handler that ignores its parameters and returns
// text.
func saysFor[P any](text string) func(context.Context, P) (string, error) {
	return func(context.Context, P) (string, error) { return text, nil }
}

type zParams struct {
	Z string `json:"z"`
}

type aParams struct {
	A string `json:"a"`
}

func TestTemplatesMatchInRegistrationOrder(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("templates")
	fastmcp.AddResourceTemplate(s, "o://{z}", saysFor[zParams]("first"))
	fastmcp.AddResourceTemplate(s, "o://{a}", saysFor[aParams]("second"))

	got := readContents(t, s, "o://1")

	if got.Text != "first" {
		t.Fatalf("got %+v", got)
	}
}

func TestRefusedValueFallsThroughToTheNextTemplate(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("templates")
	fastmcp.AddResourceTemplate(s, "f://{a}", saysFor[aParams]("screened"))
	fastmcp.AddResourceTemplate(s, "f://{z}", saysFor[zParams]("exempt"), fastmcp.ExemptParams("z"))

	got := readContents(t, s, "f://..")

	if got.Text != "exempt" {
		t.Fatalf("got %+v", got)
	}
}

func TestFixedResourceWinsOverATemplate(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("templates")
	fastmcp.AddResourceTemplate(s, "note://{id}", readNoteID)
	fastmcp.AddResource(s, "note://fixed", returns("fixed", nil))

	got := readContents(t, s, "note://fixed")

	if got.Text != "fixed" {
		t.Fatalf("got %+v", got)
	}
}

type gitParams struct {
	Ref string `json:"git-ref"`
}

func TestTemplateVariableMayHaveAHyphen(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("templates")
	fastmcp.AddResourceTemplate(s, "git://{git-ref}", func(_ context.Context, p gitParams) (string, error) {
		return "ref " + p.Ref, nil
	})
	res, err := connect(t, s).ListResourceTemplates(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	got := readContents(t, s, "git://main")

	if got.Text != "ref main" || res.ResourceTemplates[0].URITemplate != "git://{git-ref}" {
		t.Fatalf("got %+v, listed %+v", got, res.ResourceTemplates[0])
	}
}

type dollarParams struct {
	Top string `json:"$top"`
}

func TestTemplateVariableMayStartWithDollar(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("templates")
	fastmcp.AddResourceTemplate(s, "query://{$top}", func(_ context.Context, p dollarParams) (string, error) {
		return p.Top, nil
	})
	got := readContents(t, s, "query://7")
	if got.Text != "7" {
		t.Fatalf("got %+v", got)
	}
}

type partsParams struct {
	Parts []string `json:"parts"`
}

type anyParams struct {
	Any any `json:"any"`
}

type mapParams struct {
	Map map[string]string `json:"map"`
}

type nestedParams struct {
	Nested struct {
		Inner []*string `json:"inner"`
	} `json:"nested"`
}

// echo returns a template handler that returns its parameters as JSON, so
// a test sees any value the screen let through.
func echo[P any](_ context.Context, p P) (P, error) { return p, nil }

func TestTemplateRefusesTraversalInDecodedValues(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("templates")
	fastmcp.AddResourceTemplate(s, "parts://{parts}", echo[partsParams])
	fastmcp.AddResourceTemplate(s, "any://{any}", echo[anyParams])
	fastmcp.AddResourceTemplate(s, "map://{map}", echo[mapParams])
	fastmcp.AddResourceTemplate(s, "nested://{nested}", echo[nestedParams])
	cases := map[string]string{
		"list of segments":     "parts://" + url.PathEscape(`["..","..","etc","passwd"]`),
		"escaped dots in any":  "any://" + url.PathEscape(`"\u002e\u002e\u002f\u002e\u002e\u002fetc"`),
		"absolute path in any": "any://" + url.PathEscape(`["/etc/passwd"]`),
		"map value":            "map://" + url.PathEscape(`{"k":"../../etc"}`),
		"map key":              "map://" + url.PathEscape(`{"/etc":"v"}`),
		"nested pointer":       "nested://" + url.PathEscape(`{"inner":["C:\\x"]}`),
	}
	for name, uri := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := readError(t, s, uri)

			if got.Code != jsonrpc.CodeInvalidParams || got.Message != "Resource not found: '"+uri+"'" {
				t.Fatalf("got %d %q", got.Code, got.Message)
			}
		})
	}
}

func TestTemplateAcceptsSafeDecodedValues(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("templates")
	fastmcp.AddResourceTemplate(s, "parts://{parts}", echo[partsParams])

	got := readContents(t, s, "parts://"+url.PathEscape(`["a","b"]`))

	if got.Text != `{"parts":["a","b"]}` {
		t.Fatalf("got %+v", got)
	}
}

func TestTemplateRawResultGetsURIMIMETypeAndCache(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("templates", fastmcp.WithCache(time.Minute, "private"))
	fastmcp.AddResourceTemplate(s, "raw://{id}", func(context.Context, noteParams) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{Text: "x"}}}, nil
	}, fastmcp.MIMEType("text/csv"))

	res, err := connect(t, s).ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "raw://1"})
	if err != nil {
		t.Fatal(err)
	}

	got := res.Contents[0]
	if got.URI != "raw://1" || got.MIMEType != "text/csv" || res.TTLMs != 60000 || res.CacheScope != "private" {
		t.Fatalf("got %s", wireJSON(t, res))
	}
}

func TestTemplateNilResultIsAnError(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("templates")
	fastmcp.AddResourceTemplate(s, "raw://{id}", func(context.Context, noteParams) (*mcp.ReadResourceResult, error) {
		return nil, nil
	})

	got := readError(t, s, "raw://1")

	if got.Message != "reading resource raw://1: read handler returned nil information" {
		t.Fatalf("got %d %q", got.Code, got.Message)
	}
}

type petIDParams struct {
	ID string `json:"pet.id"`
}

func TestTemplateVariableMayHaveADot(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("pets")
	fastmcp.AddResourceTemplate(s, "pets://{pet.id}", func(_ context.Context, p petIDParams) (string, error) { return p.ID, nil })
	if got := readContents(t, s, "pets://Milo"); got.Text != "Milo" {
		t.Errorf("resource = %+v", got)
	}
}
