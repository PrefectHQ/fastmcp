package oauth_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"testing"

	"github.com/prefectlabs/fastmcp-go/oauth"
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

// redirectVectors is testdata/redirect.json: Python FastMCP's verdicts on
// redirect URIs.
type redirectVectors struct {
	Matches []struct {
		URI     string `json:"uri"`
		Pattern string `json:"pattern"`
		Match   bool   `json:"match"`
	} `json:"matches_allowed_pattern"`
	Validate []struct {
		URI      string   `json:"uri"`
		Patterns []string `json:"patterns"`
		Valid    bool     `json:"valid"`
	} `json:"validate_redirect_uri"`
	ApplicationType []struct {
		URI             string  `json:"uri"`
		ApplicationType *string `json:"application_type"`
		Allowed         bool    `json:"allowed"`
	} `json:"application_type"`
	Loopback []struct {
		Host     string `json:"host"`
		Loopback bool   `json:"loopback"`
	} `json:"is_loopback_host"`
	Registered []struct {
		Requested  string `json:"requested"`
		Registered string `json:"registered"`
		Match      bool   `json:"match"`
	} `json:"registered_loopback"`
	ClientRedirects []struct {
		URL    string      `json:"url"`
		Params [][2]string `json:"params"`
		Iss    string      `json:"iss"`
		Result string      `json:"result"`
	} `json:"build_client_redirect"`
}

func loadRedirectVectors(t *testing.T) redirectVectors {
	t.Helper()
	var v redirectVectors
	readVectors(t, "redirect.json", &v)
	return v
}

// goStricterRedirects are URIs Python accepts and Go refuses, because Go
// does not convert a host outside ASCII with IDNA.
var goStricterRedirects = map[string]bool{"https://bücher.example/cb": true}

func TestMatchesAllowedPatternMatchesPython(t *testing.T) {
	t.Parallel()
	for _, c := range loadRedirectVectors(t).Matches {
		if got := oauth.MatchesAllowedPattern(c.URI, c.Pattern); got != c.Match && !goStricterRedirects[c.URI] {
			t.Errorf("MatchesAllowedPattern(%q, %q) = %v, want %v", c.URI, c.Pattern, got, c.Match)
		}
	}
}

func TestValidateRedirectURIMatchesPython(t *testing.T) {
	t.Parallel()
	for _, c := range loadRedirectVectors(t).Validate {
		if got := oauth.ValidateRedirectURI(c.URI, c.Patterns); got != c.Valid && !goStricterRedirects[c.URI] {
			t.Errorf("ValidateRedirectURI(%q, %q) = %v, want %v", c.URI, c.Patterns, got, c.Valid)
		}
	}
}

func TestRedirectAllowedForApplicationTypeMatchesPython(t *testing.T) {
	t.Parallel()
	for _, c := range loadRedirectVectors(t).ApplicationType {
		appType := ""
		if c.ApplicationType != nil {
			appType = *c.ApplicationType
		}
		if got := oauth.RedirectAllowedForApplicationType(c.URI, appType); got != c.Allowed && !goStricterRedirects[c.URI] {
			t.Errorf("RedirectAllowedForApplicationType(%q, %q) = %v, want %v", c.URI, appType, got, c.Allowed)
		}
	}
}

func TestIsLoopbackHostMatchesPython(t *testing.T) {
	t.Parallel()
	for _, c := range loadRedirectVectors(t).Loopback {
		if got := oauth.IsLoopbackHost(c.Host); got != c.Loopback {
			t.Errorf("IsLoopbackHost(%q) = %v, want %v", c.Host, got, c.Loopback)
		}
	}
}

func TestMatchesRegisteredRedirectURIMatchesPython(t *testing.T) {
	t.Parallel()
	for _, c := range loadRedirectVectors(t).Registered {
		if got := oauth.MatchesRegisteredRedirectURI(c.Requested, []string{c.Registered}); got != c.Match {
			t.Errorf("MatchesRegisteredRedirectURI(%q, %q) = %v, want %v", c.Requested, c.Registered, got, c.Match)
		}
	}
}

func TestBuildClientRedirectMatchesPython(t *testing.T) {
	t.Parallel()
	for _, c := range loadRedirectVectors(t).ClientRedirects {
		if got := oauth.BuildClientRedirect(c.URL, c.Params, c.Iss); got != c.Result {
			t.Errorf("BuildClientRedirect(%q, %q, %q) = %q, want %q", c.URL, c.Params, c.Iss, got, c.Result)
		}
	}
}
