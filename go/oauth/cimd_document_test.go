package oauth_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/prefectlabs/fastmcp-go/oauth"
)

// cimdVectors is testdata/cimd.json: Python FastMCP's verdicts on client
// ID metadata documents, client IDs, and cache headers.
type cimdVectors struct {
	URL       string `json:"url"`
	Documents []struct {
		Name       string          `json:"name"`
		Document   json.RawMessage `json:"document"`
		Valid      bool            `json:"valid"`
		Parsed     json.RawMessage `json:"parsed"`
		MatchesURL bool            `json:"matches_url"`
	} `json:"documents"`
	ClientIDs []struct {
		ClientID string `json:"client_id"`
		CIMD     bool   `json:"cimd"`
	} `json:"client_ids"`
}

func TestCIMDDocumentsMatchPythonVectors(t *testing.T) {
	t.Parallel()
	var vectors cimdVectors
	readVectors(t, "cimd.json", &vectors)
	for _, v := range vectors.Documents {
		t.Run(v.Name, func(t *testing.T) {
			t.Parallel()
			doc, err := oauth.ParseCIMDDocument(v.Document)
			if (err == nil) != v.Valid {
				t.Fatalf("ParseCIMDDocument error = %v, want valid %v", err, v.Valid)
			}
			if err != nil {
				return
			}
			got, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			var want bytes.Buffer
			if err := json.Compact(&want, v.Parsed); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want.Bytes()) {
				t.Errorf("document =\n%s\nwant\n%s", got, want.Bytes())
			}
		})
	}
}

func TestCIMDClientIDsMatchPythonVectors(t *testing.T) {
	t.Parallel()
	var vectors cimdVectors
	readVectors(t, "cimd.json", &vectors)
	for _, v := range vectors.ClientIDs {
		t.Run(v.ClientID, func(t *testing.T) {
			t.Parallel()
			if got := oauth.IsCIMDClientID(v.ClientID); got != v.CIMD {
				t.Errorf("IsCIMDClientID = %v, want %v", got, v.CIMD)
			}
		})
	}
}

func TestIsCIMDClientIDRefusesWhatURLParsingRefuses(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"https://[::1/metadata.json", "https://client.example.com/;params"} {
		if oauth.IsCIMDClientID(id) {
			t.Errorf("IsCIMDClientID(%q) = true, want false", id)
		}
	}
}

func TestParseCIMDDocumentRefusesInvalidMembers(t *testing.T) {
	t.Parallel()
	const base = `"client_id": "https://client.example.com/c.json", "redirect_uris": ["http://localhost/cb"]`
	cases := map[string]string{
		"not JSON":                     `{`,
		"client_id null":               `{"client_id": null, "redirect_uris": ["http://localhost/cb"]}`,
		"client_id a number":           `{"client_id": 5, "redirect_uris": ["http://localhost/cb"]}`,
		"client_id not http":           `{"client_id": "ftp://client.example.com/c.json", "redirect_uris": ["http://localhost/cb"]}`,
		"redirect_uris null":           `{"client_id": "https://client.example.com/c.json", "redirect_uris": null}`,
		"redirect_uri with bad IPv6":   `{"client_id": "https://client.example.com/c.json", "redirect_uris": ["http://[::1/cb"]}`,
		"redirect_uri only whitespace": `{"client_id": "https://client.example.com/c.json", "redirect_uris": ["\u001f\t"]}`,
		"grant_types null":             `{` + base + `, "grant_types": null}`,
		"grant_types not strings":      `{` + base + `, "grant_types": [1]}`,
		"contacts not a list":          `{` + base + `, "contacts": "a@example.com"}`,
		"scope not a string":           `{` + base + `, "scope": ["read"]}`,
		"jwks_uri not a URL":           `{` + base + `, "jwks_uri": "not a url"}`,
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			doc, err := oauth.ParseCIMDDocument([]byte(data))
			if !errors.Is(err, oauth.ErrInvalidCIMD) {
				t.Errorf("ParseCIMDDocument = %+v, %v, want ErrInvalidCIMD", doc, err)
			}
		})
	}
}

func TestParseCIMDDocumentAcceptsNullOptionalMembers(t *testing.T) {
	t.Parallel()
	doc, err := oauth.ParseCIMDDocument([]byte(`{
		"client_id": "https://client.example.com/c.json",
		"redirect_uris": ["http://localhost/cb"],
		"client_name": null, "contacts": null, "jwks": null, "jwks_uri": null, "scope": null
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if doc.ClientName != "" || doc.Contacts != nil || doc.JWKS != nil || doc.JWKSURI != "" || doc.Scope != "" {
		t.Errorf("document = %+v, want the null members left empty", doc)
	}
}
