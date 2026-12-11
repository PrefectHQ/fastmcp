package oauth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The keys Python FastMCP's _make_client_key gives the same requests, so
// a remembered decision carries between Go and Python replicas.
func TestConsentKeyMatchesPythonForANormalizedURI(t *testing.T) {
	t.Parallel()
	cases := []struct {
		clientID, redirectURI string
		scopes                []string
		want                  string
	}{
		{"client-1", "http://localhost:3000/callback", []string{"read", "write"}, "1fd7fc173fda71d678c6142ed1b89dca10aa0ea61fd231b4d47d2b9f9a26fbdb"},
		{"client-1", "http://localhost:3000/callback", []string{"write", "read", "read"}, "1fd7fc173fda71d678c6142ed1b89dca10aa0ea61fd231b4d47d2b9f9a26fbdb"},
		{"c", "https://h/", nil, "f4112247e68ed8b32618b0997ea86192a0e5e8f6b0389e2b78b3ef6486205773"},
	}
	for _, c := range cases {
		if got := consentKey(c.clientID, c.redirectURI, c.scopes); got != c.want {
			t.Errorf("consentKey(%q, %q, %q) = %s, want %s", c.clientID, c.redirectURI, c.scopes, got, c.want)
		}
	}
}

// A remembered decision covers only the redirect URI the page showed,
// byte for byte.
func TestConsentKeyIsExactOnTheRedirectURI(t *testing.T) {
	t.Parallel()
	base := consentKey("c", "https://app.example/cb", nil)
	for _, variant := range []string{"https://app.example/cb;evil", "https://APP.example/cb", "https://app.example/cb/", "https://app.example/cb#frag", "HTTPS://app.example/cb"} {
		if consentKey("c", variant, nil) == base {
			t.Errorf("%s shares a key with https://app.example/cb", variant)
		}
	}
}

func TestPyJSONStringEscapesAsPython(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"plain":            `"plain"`,
		"\b\f\r\t\x01":     `"\b\f\r\t\u0001"`,
		"a\"b\\c\n":        `"a\"b\\c\n"`,
		"\x7f":             `"\u007f"`,
		"\u00e9\U0001F600": "\"\\u00e9\\ud83d\\ude00\"",
	}
	for in, want := range cases {
		if got := pyJSONString(in); got != want {
			t.Errorf("pyJSONString(%q) = %s, want %s", in, got, want)
		}
	}
}

// consentTestProxy is a proxy for rendering and cookie checks.
func consentTestProxy(t *testing.T) *Proxy {
	t.Helper()
	return newInternalProxy(t, nil, func(o *ProxyOptions) { o.Consent = ConsentRequired }).Proxy
}

func TestConsentPageNamesTheDocumentHost(t *testing.T) {
	t.Parallel()
	p := consentTestProxy(t)
	txn := ProxyTransaction{TxnID: "txn", ClientID: "https://client.example/metadata.json", ClientRedirectURI: "http://localhost:3000/cb"}
	page := string(p.renderConsentPage(txn, &Client{ClientName: "Docs", CIMD: &CIMDDocument{}}, "csrf"))
	if !strings.Contains(page, "Verified domain: <strong>client.example</strong>") {
		t.Errorf("page has no verified domain:\n%s", page)
	}
}

func TestSignedCookiesRefuseTampering(t *testing.T) {
	t.Parallel()
	p := consentTestProxy(t)
	signed := p.signCookie("payload")
	cases := map[string]string{
		"no signature":      "payload",
		"signature not b64": "payload.!!!",
		"another payload":   "other" + signed[len("payload"):],
		"another signature": "payload." + strings.Repeat("A", 44),
	}
	for name, value := range cases {
		if _, ok := p.verifyCookie(value); ok {
			t.Errorf("%s: verifyCookie(%q) accepted", name, value)
		}
	}
	if payload, ok := p.verifyCookie(signed); !ok || payload != "payload" {
		t.Errorf("verifyCookie(signed) = %q, %v", payload, ok)
	}
}

func TestCookiesAreSignedWithTheSigningKeyWithoutASecret(t *testing.T) {
	t.Parallel()
	withSecret := consentTestProxy(t)
	withoutSecret := newInternalProxy(t, nil, func(o *ProxyOptions) {
		o.UpstreamClientSecret = ""
		o.JWTSigningKey = "signing key"
		o.Consent = ConsentRequired
	}).Proxy
	signed := withoutSecret.signCookie("payload")
	if _, ok := withoutSecret.verifyCookie(signed); !ok {
		t.Error("a proxy without a secret refuses its own cookie")
	}
	if _, ok := withSecret.verifyCookie(signed); ok {
		t.Error("a proxy with another key accepts the cookie")
	}
}

// Cookies whose payload is not what the proxy writes are ignored, even
// when signed.
func TestConsentCookiesIgnoreMalformedPayloads(t *testing.T) {
	t.Parallel()
	p := consentTestProxy(t)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/consent", http.NoBody)
	for name, value := range map[string]string{
		"__MCP_CONSENT_STATE_unsigned": "e30=.bad",
		"__MCP_CONSENT_STATE_not_json": p.signCookie("bm90IGpzb24="),
		"__MCP_CONSENT_STATE_no_txn":   p.signCookie("e30="),
		"__MCP_APPROVED_CLIENTS":       p.signCookie("e30="),
		"other":                        "x",
	} {
		req.AddCookie(&http.Cookie{Name: name, Value: value}) //nolint:gosec // G124: a cookie a browser sends.
	}
	if states := p.consentStates(req); len(states) != 0 {
		t.Errorf("consentStates = %v", states)
	}
	if keys := p.readListCookie(req, cookieApproved); keys != nil {
		t.Errorf("readListCookie = %v", keys)
	}
}
