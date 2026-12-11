package oauth

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseQuerySkipsEmptyPairsAndKeepsTheLastValue(t *testing.T) {
	t.Parallel()
	got := parseQuery("a=1&&a=2&b+c=d%20e&f")
	if len(got) != 3 || got["a"] != "2" || got["b c"] != "d e" || got["f"] != "" {
		t.Errorf("parseQuery = %v", got)
	}
}

func TestReadBodyRefusesADeclaredLengthOverTheLimit(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(""))
	req.ContentLength = maxBodySize + 1
	if _, err := readBody(req, maxBodySize); !errors.Is(err, errBodyTooLarge) {
		t.Errorf("readBody = %v", err)
	}
}

func TestReadMultipartFailsOnAnUnreadableBody(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", io.MultiReader(strings.NewReader("x"), errReader{}))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
	if _, err := readForm(req); err == nil {
		t.Error("readForm succeeded")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("reset") }

func TestWriteJSONAnswersAValueThatDoesNotEncode(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	writeJSON(rec, http.StatusOK, make(chan int))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("writeJSON = %d", rec.Code)
	}
}

func TestPyQuote(t *testing.T) {
	t.Parallel()
	if got := pyQuote("http://h/a b/é?x=<1>", ":/%#?=@[]!$&'()*+,;"); got != "http://h/a%20b/%C3%A9?x=%3C1%3E" {
		t.Errorf("pyQuote = %q", got)
	}
}

func TestPyListRepr(t *testing.T) {
	t.Parallel()
	if got := pyListRepr([]string{"a", "it's", `both'"`, `back\slash`}); got != `['a', "it's", 'both\'"', 'back\\slash']` {
		t.Errorf("pyListRepr = %s", got)
	}
}

func TestPyUnquoteReplacesBytesThatAreNotUTF8(t *testing.T) {
	t.Parallel()
	if got := pyUnquote("a%ffb%zz%4"); got != "a�b%zz%4" {
		t.Errorf("pyUnquote = %q", got)
	}
}

func TestPyURLStringAddsTheSlashANetlocNeeds(t *testing.T) {
	t.Parallel()
	// Python's urlunparse(("http", "h", "p", "", "", "")) is "http://h/p".
	if got := (pyURL{scheme: "http", netloc: "h", path: "p"}).String(); got != "http://h/p" {
		t.Errorf("String = %q", got)
	}
}

func TestErrorTypesHaveMessages(t *testing.T) {
	t.Parallel()
	if got := authFailed("no").Error(); got != "no" {
		t.Errorf("Error = %q", got)
	}
}

func TestParseHostPortSkipsUserinfo(t *testing.T) {
	t.Parallel()
	host, port, hasPort := parseHostPort("user:pw@[::1]:8080")
	if host != "::1" || port != "8080" || !hasPort {
		t.Errorf("parseHostPort = %q %q %v", host, port, hasPort)
	}
}

func TestMatchesAllowedPatternRefusesAPatternThatDoesNotSplit(t *testing.T) {
	t.Parallel()
	if MatchesAllowedPattern("http://localhost/cb", "http://[::1/*") {
		t.Error("matched a broken pattern")
	}
}
