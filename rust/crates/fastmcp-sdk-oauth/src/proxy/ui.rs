//! The pages an [`OAuthProxy`](super::OAuthProxy) shows a person in the
//! browser: the consent page and its error page, Python `FastMCP`'s
//! `oauth_proxy/ui.py`.  Every value from a client or a request is
//! escaped for HTML, and the operator's URLs are used only when they are
//! `http` or `https`.

use axum::{
    http::{HeaderValue, StatusCode, header},
    response::{IntoResponse, Response},
};

use super::{callback::escape, consent::ConsentPage, records::ProxyTransaction};
use crate::{ClientInfo, redirect::pyurl};

/// The consent page's Content-Security-Policy, Python `FastMCP`'s.  It
/// leaves out `form-action`: Chrome applies `form-action` to every redirect
/// after the submission, so it would block a client whose https callback
/// redirects on to a custom scheme, and the form only posts to the page
/// itself.
pub(crate) const DEFAULT_CSP: &str =
    "default-src 'none'; style-src 'unsafe-inline'; img-src https: data:; base-uri 'none'";

/// The consent page for `transaction`: who asks, for which scopes, and the
/// redirect URI the code will go to, which is what a person must
/// recognize, with the form that approves or denies.  `client` is the
/// client as the server resolves it now, or `None` when it is gone.
pub(crate) fn consent_page(
    page: &ConsentPage,
    transaction: &ProxyTransaction,
    client: Option<&ClientInfo>,
    csrf_token: &str,
) -> String {
    let client_id = &transaction.client_id;
    let name = client
        .and_then(|c| c.client_name.as_deref())
        .filter(|n| !n.is_empty())
        .unwrap_or(client_id);
    let website = client
        .and_then(|c| c.client_uri.as_deref())
        .filter(|u| !u.is_empty())
        .unwrap_or("N/A");
    // A client resolved from its metadata document is vouched for by the
    // host that serves the document, which the page names.
    let document_host = client
        .filter(|c| c.cimd.is_some())
        .and_then(|_| pyurl::split(client_id).hostname());
    let scopes = if transaction.scopes.is_empty() {
        "None".to_owned()
    } else {
        transaction.scopes.join(", ")
    };
    let server_name = page.server_name.as_deref().unwrap_or("FastMCP");
    let csp = page.csp.as_deref().unwrap_or(DEFAULT_CSP);
    let csp = if csp.is_empty() {
        String::new()
    } else {
        format!(
            "<meta http-equiv=\"Content-Security-Policy\" content=\"{}\">\n",
            escape(csp)
        )
    };
    let icon = web_url(page.server_icon_url.as_deref()).map_or_else(String::new, |icon| {
        format!(
            "<img src=\"{}\" alt=\"{}\" class=\"logo\">\n",
            escape(icon),
            escape(server_name)
        )
    });
    let server = match web_url(page.server_website_url.as_deref()) {
        Some(url) => format!(
            "<a href=\"{}\" target=\"_blank\" rel=\"noopener noreferrer\">{}</a>",
            escape(url),
            escape(server_name)
        ),
        None => escape(server_name),
    };
    let badge = document_host.map_or_else(String::new, |host| {
        format!(
            "<div class=\"cimd-badge\">&#x2713; Verified domain: <strong>{}</strong></div>\n",
            escape(&host)
        )
    });
    let redirect_uri = escape(&transaction.client_redirect_uri);
    let host = escape(&redirect_host(&transaction.client_redirect_uri));
    let (name, website, client_id) = (escape(name), escape(website), escape(client_id));
    let (scopes, txn_id, csrf) = (
        escape(&scopes),
        escape(&transaction.txn_id),
        escape(csrf_token),
    );
    format!(
        r#"<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>Application Access Request</title>
<style>
{STYLE}
</style>
{csp}</head>
<body>
<div class="container">
{icon}<h1>Application Access Request</h1>
<div class="info-box">
<p>The application <strong>{name}</strong> wants to access the MCP server <strong>{server}</strong>. Please ensure you recognize the callback address below.</p>
</div>
{badge}<div class="redirect-section">
<span class="label">Credentials will be sent to:</span>
<div class="host">{host}</div>
<div class="value">{redirect_uri}</div>
</div>
<details>
<summary>Advanced Details</summary>
<div class="detail-row"><div class="detail-label">Application Name:</div><div class="detail-value">{name}</div></div>
<div class="detail-row"><div class="detail-label">Application Website:</div><div class="detail-value">{website}</div></div>
<div class="detail-row"><div class="detail-label">Application ID:</div><div class="detail-value">{client_id}</div></div>
<div class="detail-row"><div class="detail-label">Redirect URI:</div><div class="detail-value">{redirect_uri}</div></div>
<div class="detail-row"><div class="detail-label">Requested Scopes:</div><div class="detail-value">{scopes}</div></div>
</details>
<form id="consentForm" method="POST" action="">
<input type="hidden" name="txn_id" value="{txn_id}">
<input type="hidden" name="csrf_token" value="{csrf}">
<div class="button-group">
<button type="submit" name="action" value="approve" class="btn-approve">Allow Access</button>
<button type="submit" name="action" value="deny" class="btn-deny">Deny</button>
</div>
</form>
</div>
<p class="help">Why am I seeing this? This server asks for your consent before a new client connects, so that a client cannot get access in your name without your knowledge: a <a href="https://modelcontextprotocol.io/specification/2025-06-18/basic/security_best_practices#confused-deputy-problem" target="_blank" rel="noopener noreferrer">confused deputy attack</a>.</p>
</body>
</html>
"#
    )
}

const STYLE: &str = r#"body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; background: #f9fafb; color: #111827; margin: 0; padding: 40px 16px; }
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
.help { max-width: 520px; margin: 16px auto 0; font-size: 13px; color: #6b7280; }"#;

/// `url` when it is an `http` or `https` URL, which is safe in an `href`
/// or a `src`.
fn web_url(url: Option<&str>) -> Option<&str> {
    url.filter(|url| {
        let scheme = pyurl::split(url).scheme;
        scheme == "http" || scheme == "https"
    })
}

/// The host, and port, a redirect URI sends the code to, which the page
/// shows on its own line so that a long URI cannot hide it.  The proxy
/// refuses redirect URIs with userinfo, so the host is all of the netloc.
fn redirect_host(uri: &str) -> String {
    pyurl::split(uri).netloc.to_lowercase()
}

/// Answers with an HTML page that no other site may frame, which stops a
/// site from overlaying the consent buttons to trick a click:
/// `X-Frame-Options` for older browsers, and the CSP `frame-ancestors`
/// directive, which a meta tag cannot carry, for current ones.
pub(crate) fn secure_page(status: StatusCode, page: String) -> Response {
    let headers = [
        (
            header::CONTENT_TYPE,
            HeaderValue::from_static("text/html; charset=utf-8"),
        ),
        (header::CACHE_CONTROL, HeaderValue::from_static("no-store")),
        (header::X_FRAME_OPTIONS, HeaderValue::from_static("DENY")),
        (
            header::CONTENT_SECURITY_POLICY,
            HeaderValue::from_static("frame-ancestors 'none'"),
        ),
    ];
    (status, headers, page).into_response()
}

/// An error page for the consent page or the callback that no other site
/// may frame.  `message` is escaped.
pub(crate) fn consent_error(status: StatusCode, message: &str) -> Response {
    let page = format!(
        "<!DOCTYPE html>\n<html lang=\"en\">\n<head>\n<meta charset=\"UTF-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1.0\">\n<title>Error</title>\n</head>\n<body>\n<h1>Error</h1>\n<p>{}</p>\n</body>\n</html>\n",
        escape(message)
    );
    secure_page(status, page)
}

#[cfg(test)]
mod tests {
    use super::consent_page;
    use crate::{
        ClientInfo,
        cimd::{CimdClient, CimdDocument},
        proxy::{consent::ConsentPage, records::ProxyTransaction},
    };

    const CLIENT_ID: &str = "https://app.example.com/client.json";

    fn transaction() -> ProxyTransaction {
        serde_json::from_value(serde_json::json!({
            "txn_id": "t",
            "client_id": CLIENT_ID,
            "client_redirect_uri": "https://app.example.com/cb",
            "client_state": "",
            "code_challenge_method": "S256",
            "scopes": [],
            "created_at": 0.0,
        }))
        .unwrap()
    }

    /// A client resolved from its metadata document names the host that
    /// serves the document, which vouches for it, and its website.
    #[test]
    fn a_metadata_document_client_shows_its_verified_domain() {
        let document = serde_json::json!({
            "client_id": CLIENT_ID,
            "client_name": "App",
            "client_uri": "https://app.example.com",
            "redirect_uris": ["https://app.example.com/cb"],
            "token_endpoint_auth_method": "none",
        });
        let document = CimdDocument::from_json(document.to_string().as_bytes()).unwrap();
        let mut client = ClientInfo::new(CLIENT_ID);
        client.client_uri = Some("https://app.example.com".to_owned());
        client.cimd = Some(CimdClient::new(document, None));

        let page = consent_page(&ConsentPage::new(), &transaction(), Some(&client), "c");

        assert!(page.contains("Verified domain: <strong>app.example.com</strong>"));
        assert!(page.contains("<div class=\"detail-value\">https://app.example.com</div>"));
        assert!(page.contains("Requested Scopes:</div><div class=\"detail-value\">None"));
    }
}
