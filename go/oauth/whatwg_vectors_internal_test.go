package oauth

import (
	"encoding/json"
	"io/fs"
	"os"
	"strings"
	"testing"
)

// readVectors decodes a vector file that testdata/vectors.py wrote.
func readVectors(t *testing.T, name string, into any) {
	t.Helper()
	data, err := fs.ReadFile(os.DirFS("testdata"), name)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, into); err != nil {
		t.Fatal(err)
	}
}

// goStricterURLs are the inputs pydantic's AnyUrl accepts and normalizeURL
// refuses: hosts outside ASCII, which AnyUrl converts with IDNA.
var goStricterURLs = map[string]bool{
	"https://bücher.example/cb": true,
	// A file URL is never a safe redirect URI, so only its plain
	// file:/// form is read.
	"file://host/x": true,
}

// TestNormalizeURLMatchesAnyURL checks normalizeURL against what pydantic's
// AnyUrl made of each string in testdata/urls.json.
func TestNormalizeURLMatchesAnyURL(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Cases []struct {
			Input string  `json:"input"`
			URL   *string `json:"url"`
		} `json:"cases"`
	}
	readVectors(t, "urls.json", &vectors)
	for _, c := range vectors.Cases {
		got, ok := normalizeURL(c.Input)
		switch {
		case goStricterURLs[c.Input]:
			if ok {
				t.Errorf("normalizeURL(%q) = %q, want a refusal", c.Input, got)
			}
		case c.URL == nil:
			if ok {
				t.Errorf("normalizeURL(%q) = %q, want a refusal as AnyUrl's", c.Input, got)
			}
		case !ok || got != *c.URL:
			t.Errorf("normalizeURL(%q) = %q, %v, want %q", c.Input, got, ok, *c.URL)
		}
	}
}

// TestConstructRedirectURIMatchesSDK checks constructRedirectURI against
// the MCP SDK's construct_redirect_uri in testdata/redirect.json.
func TestConstructRedirectURIMatchesSDK(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Cases []struct {
			Base   string      `json:"base"`
			Params [][2]string `json:"params"`
			Result string      `json:"result"`
		} `json:"construct_redirect_uri"`
	}
	readVectors(t, "redirect.json", &vectors)
	for _, c := range vectors.Cases {
		params := make([]queryParam, len(c.Params))
		for i, p := range c.Params {
			params[i] = queryParam{p[0], p[1]}
		}
		if got := constructRedirectURI(c.Base, params); got != c.Result {
			t.Errorf("constructRedirectURI(%q, %q) = %q, want %q", c.Base, c.Params, got, c.Result)
		}
	}
}

// TestKeepEmptyPathMatchesPydantic checks keepEmptyPath against what
// pydantic's url_preserve_empty_path makes of each URL in
// testdata/urls.json.
func TestKeepEmptyPathMatchesPydantic(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Cases []struct {
			Input     string  `json:"input"`
			URL       *string `json:"url"`
			Preserved *string `json:"url_preserving_empty_path"`
		} `json:"cases"`
	}
	readVectors(t, "urls.json", &vectors)
	for _, c := range vectors.Cases {
		if c.URL == nil || goStricterURLs[c.Input] {
			continue
		}
		if got := keepEmptyPath(c.Input, *c.URL); got != *c.Preserved {
			t.Errorf("keepEmptyPath(%q, %q) = %q, want %q", c.Input, *c.URL, got, *c.Preserved)
		}
	}
}

// TestURLMessageMatchesPydantic checks urlMessage against pydantic's
// message for each string in testdata/urls.json that AnyUrl refuses.
func TestURLMessageMatchesPydantic(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Cases []struct {
			Input string  `json:"input"`
			Error *string `json:"error"`
		} `json:"cases"`
	}
	readVectors(t, "urls.json", &vectors)
	for _, c := range vectors.Cases {
		if c.Error == nil || goStricterURLs[c.Input] {
			continue
		}
		if got := urlMessage(c.Input); got != *c.Error {
			t.Errorf("urlMessage(%q) = %q, want %q", c.Input, got, *c.Error)
		}
	}
}

// TestParsePyURLMatchesURLParse checks parsePyURL and pyURL.String against
// Python's urlparse and urlunparse in testdata/urls.json.
func TestParsePyURLMatchesURLParse(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Cases []struct {
			Input     string  `json:"input"`
			Error     bool    `json:"error"`
			Scheme    string  `json:"scheme"`
			Netloc    string  `json:"netloc"`
			Path      string  `json:"path"`
			Params    string  `json:"params"`
			Query     string  `json:"query"`
			Fragment  string  `json:"fragment"`
			Hostname  *string `json:"hostname"`
			Username  *string `json:"username"`
			Password  *string `json:"password"`
			Unparse   string  `json:"unparse"`
			WithQuery string  `json:"with_query"`
		} `json:"urlparse"`
	}
	readVectors(t, "urls.json", &vectors)
	for _, c := range vectors.Cases {
		u, err := parsePyURL(c.Input)
		if (err != nil) != c.Error {
			t.Errorf("parsePyURL(%q) error = %v, want error %v", c.Input, err, c.Error)
			continue
		}
		if c.Error {
			continue
		}
		got := []string{u.scheme, u.netloc, u.path, u.params, u.query, u.fragment, u.String()}
		want := []string{c.Scheme, c.Netloc, c.Path, c.Params, c.Query, c.Fragment, c.Unparse}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("parsePyURL(%q) = %q, want %q", c.Input, got, want)
		}
		user, password := u.userinfo()
		hostname := u.hostname()
		if derefOr(c.Hostname) != hostname || derefOr(c.Username) != user || derefOr(c.Password) != password {
			t.Errorf("parsePyURL(%q) host and userinfo = %q %q %q, want %v %v %v", c.Input, hostname, user, password, c.Hostname, c.Username, c.Password)
		}
		u.query = "a=1"
		if got := u.String(); got != c.WithQuery {
			t.Errorf("parsePyURL(%q) with a query = %q, want %q", c.Input, got, c.WithQuery)
		}
	}
}

func derefOr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// TestFnmatchMatchesPython checks fnmatch against Python's fnmatchcase.
func TestFnmatchMatchesPython(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Cases []struct {
			Name    string `json:"name"`
			Pattern string `json:"pattern"`
			Match   bool   `json:"match"`
		} `json:"fnmatch"`
	}
	readVectors(t, "urls.json", &vectors)
	for _, c := range vectors.Cases {
		if got := fnmatch(c.Name, c.Pattern); got != c.Match {
			t.Errorf("fnmatch(%q, %q) = %v, want %v", c.Name, c.Pattern, got, c.Match)
		}
	}
}
