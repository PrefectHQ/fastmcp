package openapi_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestCookieParameterPreservesDeclaredCookieHeader(t *testing.T) {
	t.Parallel()
	doc := string(readFile(t, "testdata/docs/test_cookie_parameters-L15.json"))
	doc = strings.Replace(doc, `"parameters": [`, `"parameters": [{"name":"Cookie","in":"header","schema":{"type":"string"}},`, 1)
	c := callCase{Tool: "items", Arguments: json.RawMessage(`{"Cookie":"keep=1","tag":["a","b"]}`)}
	c.Response.Status, c.Response.Body = http.StatusOK, "{}"
	sent, result := c.run(t, []byte(doc))
	if len(sent) != 1 {
		t.Fatalf("sent %d requests, result = %v", len(sent), result)
	}
	if got := sent[0].Headers["cookie"]; got != "keep=1; tag=a; tag=b" {
		t.Errorf("Cookie = %q, want keep=1; tag=a; tag=b", got)
	}
}
