//! The answer to an authorization request from a client the server does
//! not know, from Python `FastMCP`'s enhanced `AuthorizationHandler`.  A
//! browser that an MCP client opened gets a page that tells the person to
//! reconnect, since the client is waiting for a callback that will not
//! come; anything else gets JSON that points at the registration endpoint.

use axum::{
    http::{HeaderValue, StatusCode, header},
    response::{IntoResponse, Response},
};

use super::json;

/// The JSON answer, with the members in the order Python writes them.
#[derive(serde::Serialize)]
struct Help<'a> {
    error: &'a str,
    error_description: &'a str,
    #[serde(skip_serializing_if = "Option::is_none")]
    state: Option<&'a str>,
    registration_endpoint: &'a str,
    authorization_server_metadata: &'a str,
}

/// The response for `client_id`, by the request's `Accept` header.
pub(crate) fn response(
    endpoint_base: &str,
    client_id: &str,
    state: Option<&str>,
    accept: &str,
) -> Response {
    let registration = format!("{endpoint_base}/register");
    let discovery = format!("{endpoint_base}/.well-known/oauth-authorization-server");
    let mut response = if accept.contains("text/html") {
        let page = page(client_id, &registration, &discovery);
        let headers = [
            (header::CONTENT_TYPE, "text/html; charset=utf-8"),
            (header::X_FRAME_OPTIONS, "DENY"),
        ];
        (StatusCode::BAD_REQUEST, headers, page).into_response()
    } else {
        let description = format!(
            "Client ID '{client_id}' is not registered with this server. MCP clients should \
             automatically re-register by sending a POST request to the registration_endpoint \
             and retry authorization. If this persists, clear cached authentication tokens and \
             reconnect."
        );
        let body = Help {
            error: "invalid_request",
            error_description: &description,
            state,
            registration_endpoint: &registration,
            authorization_server_metadata: &discovery,
        };
        // Strings always serialize.
        let body = serde_json::to_string(&body).unwrap_or_default();
        json(
            StatusCode::BAD_REQUEST,
            body,
            &[("cache-control", "no-store")],
        )
    };
    let link = format!("<{registration}>; rel=\"http://oauth.net/core/2.1/#registration\"");
    let link = HeaderValue::from_str(&link).ok();
    response
        .headers_mut()
        .extend(link.map(|link| (header::LINK, link)));
    response
}

/// HTML with the five characters that could end a text node or an
/// attribute escaped, as Python's `html.escape` does.
fn escape(text: &str) -> String {
    let mut out = String::with_capacity(text.len());
    for c in text.chars() {
        match c {
            '&' => out.push_str("&amp;"),
            '<' => out.push_str("&lt;"),
            '>' => out.push_str("&gt;"),
            '"' => out.push_str("&quot;"),
            '\'' => out.push_str("&#x27;"),
            c => out.push(c),
        }
    }
    out
}

/// The page.  Its policy lets it load nothing but its own styles, so a
/// client ID cannot bring in a script even if escaping failed.
fn page(client_id: &str, registration: &str, discovery: &str) -> String {
    format!(
        r#"<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'" />
<title>Client Not Registered</title>
<style>
body {{ font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif; background: #f9fafb; color: #0a0a0a; display: flex; justify-content: center; padding: 3rem 1rem; }}
.container {{ background: #fff; border: 1px solid #e5e7eb; border-radius: 1rem; padding: 2.5rem; max-width: 36rem; }}
.info-box {{ border: 1px solid; border-radius: 0.5rem; padding: 1rem; margin: 1rem 0; }}
.error {{ background: #fef2f2; border-color: #f87171; }}
.warning {{ background: #fffbeb; border-color: #fbbf24; }}
code {{ background: rgba(0, 0, 0, 0.05); padding: 2px 6px; border-radius: 3px; }}
dt {{ font-weight: 600; margin-top: 0.5rem; }}
</style>
</head>
<body>
<div class="container">
<h1>Client Not Registered</h1>
<div class="info-box error">
<p>The client ID <code>{client_id}</code> was not found in the server's client registry.</p>
</div>
<div class="info-box warning">
<p>Your MCP client opened this page to complete OAuth authorization, but the server did not recognize its client ID. To fix this:</p>
<ul>
<li>Close this browser window</li>
<li>Clear authentication tokens in your MCP client (or restart it)</li>
<li>Try connecting again - your client should automatically re-register</li>
</ul>
</div>
<details>
<summary>Server endpoints</summary>
<dl>
<dt>Registration endpoint</dt><dd>{registration}</dd>
<dt>Authorization server metadata</dt><dd>{discovery}</dd>
</dl>
</details>
</div>
</body>
</html>
"#,
        client_id = escape(client_id),
        registration = escape(registration),
        discovery = escape(discovery),
    )
}
