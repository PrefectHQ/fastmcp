package oauth

import (
	"bytes"
	"cmp"
	"html/template"
	"net/http"
	"strconv"
	"strings"
)

// consentPageData is what the consent page shows. html/template escapes
// each value for where it appears, and refuses a URL whose scheme is not
// safe in an href or src, so text a client registered cannot inject
// markup or script.
type consentPageData struct {
	CSP           string
	ServerName    string
	ServerIcon    string
	ServerWebsite string
	Client        string
	ClientID      string
	ClientWebsite string
	RedirectURI   string
	RedirectHost  string
	Scopes        string
	DocumentHost  string
	TxnID         string
	CSRFToken     string
}

// renderConsentPage renders the consent page for txn: who asks, for which
// scopes, and the redirect URI the code will go to, which is what a user
// must recognize, with the form that approves or denies.
func (p *Proxy) renderConsentPage(txn ProxyTransaction, client *Client, csrfToken string) []byte {
	page := p.opts.ConsentPage
	data := consentPageData{
		CSP:           cmp.Or(page.CSP, defaultConsentCSP),
		ServerName:    cmp.Or(page.ServerName, "FastMCP"),
		ServerIcon:    page.ServerIconURL,
		ServerWebsite: page.ServerWebsiteURL,
		Client:        txn.ClientID,
		ClientID:      txn.ClientID,
		ClientWebsite: "N/A",
		RedirectURI:   txn.ClientRedirectURI,
		RedirectHost:  redirectHost(txn.ClientRedirectURI),
		Scopes:        "None",
		TxnID:         txn.TxnID,
		CSRFToken:     csrfToken,
	}
	if page.OmitCSP {
		data.CSP = ""
	}
	if len(txn.Scopes) > 0 {
		data.Scopes = strings.Join(txn.Scopes, ", ")
	}
	if client != nil {
		data.Client = cmp.Or(client.ClientName, txn.ClientID)
		data.ClientWebsite = cmp.Or(client.ClientURI, "N/A")
		// A client resolved from its metadata document is vouched for by
		// the host that serves the document, which the page names.
		if client.CIMD != nil {
			u, _ := parsePyURL(txn.ClientID)
			data.DocumentHost = u.hostname()
		}
	}
	var buf bytes.Buffer
	// The template is fixed and every value is a string, so executing it
	// into a buffer cannot fail.
	_ = consentPageTemplate.Execute(&buf, data)
	return buf.Bytes()
}

// securePage answers with an HTML page that no other site may frame,
// which stops a site from overlaying the consent buttons to trick a
// click: X-Frame-Options for older browsers, and the CSP frame-ancestors
// directive, which a meta tag cannot carry, for current ones.
func securePage(w http.ResponseWriter, status int, page []byte) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(page)))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "frame-ancestors 'none'")
	w.WriteHeader(status)
	_, _ = w.Write(page)
}

// consentError answers the consent page or the callback with an error
// page that no other site may frame.
func consentError(w http.ResponseWriter, status int, message string) {
	var buf bytes.Buffer
	_ = errorPageTemplate.Execute(&buf, map[string]string{"Title": "Error", "Message": message})
	securePage(w, status, buf.Bytes())
}

var consentPageTemplate = template.Must(template.New("consent").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>Application Access Request</title>
<style>
body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; background: #f9fafb; color: #111827; margin: 0; padding: 40px 16px; }
.container { max-width: 520px; margin: 0 auto; background: #fff; border-radius: 12px; padding: 32px; box-shadow: 0 1px 3px rgba(0,0,0,.1); }
.logo { display: block; width: 64px; height: 64px; margin: 0 auto 16px; }
h1 { font-size: 22px; text-align: center; margin: 0 0 20px; }
.info-box { background: #eff6ff; border: 1px solid #bfdbfe; border-radius: 8px; padding: 12px 16px; margin-bottom: 16px; }
.cimd-badge { background: #ecfdf5; border: 1px solid #6ee7b7; border-radius: 8px; padding: 8px 16px; margin-bottom: 16px; color: #065f46; text-align: center; }
.redirect-section { background: #fefce8; border: 1px solid #fde047; border-radius: 8px; padding: 12px 16px; margin-bottom: 16px; text-align: center; }
.redirect-section .value { font-family: ui-monospace, monospace; word-break: break-all; margin-top: 4px; }
.redirect-section .host { font-size: 1.25em; font-weight: 600; margin-top: 4px; word-break: break-all; }
.detail-row { display: flex; gap: 8px; padding: 4px 0; }
.detail-label { font-weight: 600; min-width: 150px; }
.detail-value { word-break: break-all; }
details { margin-bottom: 20px; }
.button-group { display: flex; gap: 12px; }
button { flex: 1; padding: 12px; border-radius: 8px; font-size: 16px; cursor: pointer; border: 1px solid #d1d5db; }
.btn-approve { background: #111827; color: #fff; border-color: #111827; }
.btn-deny { background: #fff; color: #111827; }
.help { max-width: 520px; margin: 16px auto 0; font-size: 13px; color: #6b7280; }
</style>
{{if .CSP}}<meta http-equiv="Content-Security-Policy" content="{{.CSP}}">
{{end}}</head>
<body>
<div class="container">
{{if .ServerIcon}}<img src="{{.ServerIcon}}" alt="{{.ServerName}}" class="logo">
{{end}}<h1>Application Access Request</h1>
<div class="info-box">
<p>The application <strong>{{.Client}}</strong> wants to access the MCP server <strong>{{if .ServerWebsite}}<a href="{{.ServerWebsite}}" target="_blank" rel="noopener noreferrer">{{.ServerName}}</a>{{else}}{{.ServerName}}{{end}}</strong>. Please ensure you recognize the callback address below.</p>
</div>
{{if .DocumentHost}}<div class="cimd-badge">&#x2713; Verified domain: <strong>{{.DocumentHost}}</strong></div>
{{end}}<div class="redirect-section">
<span class="label">Credentials will be sent to:</span>
<div class="host">{{.RedirectHost}}</div>
<div class="value">{{.RedirectURI}}</div>
</div>
<details>
<summary>Advanced Details</summary>
<div class="detail-row"><div class="detail-label">Application Name:</div><div class="detail-value">{{.Client}}</div></div>
<div class="detail-row"><div class="detail-label">Application Website:</div><div class="detail-value">{{.ClientWebsite}}</div></div>
<div class="detail-row"><div class="detail-label">Application ID:</div><div class="detail-value">{{.ClientID}}</div></div>
<div class="detail-row"><div class="detail-label">Redirect URI:</div><div class="detail-value">{{.RedirectURI}}</div></div>
<div class="detail-row"><div class="detail-label">Requested Scopes:</div><div class="detail-value">{{.Scopes}}</div></div>
</details>
<form id="consentForm" method="POST" action="">
<input type="hidden" name="txn_id" value="{{.TxnID}}">
<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
<div class="button-group">
<button type="submit" name="action" value="approve" class="btn-approve">Allow Access</button>
<button type="submit" name="action" value="deny" class="btn-deny">Deny</button>
</div>
</form>
</div>
<p class="help">Why am I seeing this? This server asks for your consent before a new client connects, so that a client cannot get access in your name without your knowledge: a <a href="https://modelcontextprotocol.io/specification/2025-06-18/basic/security_best_practices#confused-deputy-problem" target="_blank" rel="noopener noreferrer">confused deputy attack</a>.</p>
</body>
</html>
`))

// redirectHost is the host, and port, a redirect URI sends the code to,
// which the page shows on its own line so a long URI cannot hide it.
func redirectHost(uri string) string {
	// The transaction's redirect URI passed the client's rule, so it
	// parses.
	u, _ := parsePyURL(uri)
	return strings.ToLower(u.netloc)
}
