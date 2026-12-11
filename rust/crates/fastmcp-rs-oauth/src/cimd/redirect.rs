//! [`CimdClient`], the document a client was resolved from, and its
//! redirect URI rule: the client ID metadata document branch of Python
//! `FastMCP`'s `ProxyDCRClient.validate_redirect_uri`.

use super::CimdDocument;
use crate::redirect::{
    is_allowed_for_application_type, matches_allowed_pattern, normalize_url, validate_redirect_uri,
};

/// The client ID metadata document a client was resolved from, and the
/// server's redirect URI patterns, which together decide where the client
/// may be sent back to.  A [`ClientInfo`](crate::ClientInfo) that a
/// [`CimdClientManager`](super::CimdClientManager) builds carries one.
#[derive(Clone, Debug, PartialEq)]
#[non_exhaustive]
pub struct CimdClient {
    /// The document, as fetched and checked.
    pub document: CimdDocument,
    /// The server's redirect URI patterns, which a redirect URI must match
    /// as well as one of the document's `redirect_uris`; `None` leaves the
    /// decision to the document.
    pub allowed_redirect_uri_patterns: Option<Vec<String>>,
}

impl CimdClient {
    /// The client resolved from `document`, with the server's redirect URI
    /// patterns.
    pub fn new(document: CimdDocument, allowed_redirect_uri_patterns: Option<Vec<String>>) -> Self {
        Self {
            document,
            allowed_redirect_uri_patterns,
        }
    }

    /// The redirect URI an authorization request goes back to.  A
    /// `requested` URI, already normalized as pydantic's `AnyUrl` writes it,
    /// must have a safe scheme, suit `application_type`, match one of the
    /// document's `redirect_uris`, and match the server's patterns when
    /// there are any.  A request that names none gets the document's only
    /// redirect URI, when it has exactly one and it is not a pattern.  It is
    /// the client ID metadata document branch of Python `FastMCP`'s
    /// `ProxyDCRClient.validate_redirect_uri`, with
    /// `_enforce_application_type`.
    ///
    /// # Errors
    ///
    /// The message of Python's `InvalidRedirectUriError`.
    pub(crate) fn validate_redirect_uri(
        &self,
        application_type: Option<&str>,
        requested: Option<&str>,
    ) -> Result<String, String> {
        let patterns = self.allowed_redirect_uri_patterns.as_deref();
        let Some(uri) = requested else {
            let resolved = self.only_redirect_uri()?;
            // The messages leave out the URI, which came from the fetched
            // document; Python quotes it.
            if !validate_redirect_uri(Some(&resolved), patterns) {
                return Err("The CIMD redirect_uri does not match allowed patterns.".to_owned());
            }
            if !is_allowed_for_application_type(&resolved, application_type) {
                let application_type = application_type.unwrap_or("None");
                return Err(format!(
                    "The CIMD redirect_uri is not allowed for application_type '{application_type}'."
                ));
            }
            return Ok(resolved);
        };
        if !validate_redirect_uri(Some(uri), None) {
            return Err(format!("Redirect URI '{uri}' uses an unsafe scheme."));
        }
        check_application_type(uri, application_type)?;
        if !self
            .document
            .redirect_uris
            .iter()
            .any(|pattern| matches_allowed_pattern(uri, pattern))
        {
            return Err(format!(
                "Redirect URI '{uri}' does not match CIMD redirect_uris."
            ));
        }
        if patterns.is_some() && !validate_redirect_uri(Some(uri), patterns) {
            return Err(format!(
                "Redirect URI '{uri}' does not match allowed patterns."
            ));
        }
        Ok(uri.to_owned())
    }

    /// The document's only redirect URI, normalized, for a request that
    /// names none.  The error for one that does not normalize leaves out the
    /// parser's message, which quotes the fetched document; Python includes
    /// it.
    fn only_redirect_uri(&self) -> Result<String, String> {
        let [candidate] = self.document.redirect_uris.as_slice() else {
            return Err(
                "redirect_uri must be specified when CIMD lists multiple redirect_uris.".to_owned(),
            );
        };
        if candidate.contains('*') {
            return Err(
                "redirect_uri must be specified when CIMD redirect_uris uses wildcards.".to_owned(),
            );
        }
        normalize_url(candidate).map_err(|_| "Invalid CIMD redirect_uri.".to_owned())
    }
}

/// Python `FastMCP`'s `ProxyDCRClient._enforce_application_type`.
fn check_application_type(uri: &str, application_type: Option<&str>) -> Result<(), String> {
    if is_allowed_for_application_type(uri, application_type) {
        return Ok(());
    }
    let application_type = application_type.unwrap_or("None");
    Err(format!(
        "Redirect URI '{uri}' is not allowed for application_type '{application_type}'."
    ))
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::json;

    use super::CimdClient;
    use crate::cimd::CimdDocument;

    fn client(redirect_uris: &[&str], patterns: Option<&[&str]>) -> CimdClient {
        let document = json!({"client_id": "https://app.example.com/client.json", "redirect_uris": redirect_uris});
        let document = CimdDocument::from_json(document.to_string().as_bytes()).unwrap();
        CimdClient::new(
            document,
            patterns.map(|p| p.iter().map(|s| (*s).to_owned()).collect()),
        )
    }

    const LOOPBACK: &[&str] = &["http://localhost:*/callback"];
    const WEB: &[&str] = &["https://app.example.com/callback"];

    #[rstest]
    #[case::matches_pattern(
        LOOPBACK,
        None,
        None,
        Some("http://localhost:3000/callback"),
        Ok("http://localhost:3000/callback")
    )]
    #[case::other_path(
        LOOPBACK,
        None,
        None,
        Some("http://localhost:3000/other"),
        Err("Redirect URI 'http://localhost:3000/other' does not match CIMD redirect_uris.")
    )]
    #[case::unsafe_scheme(
        LOOPBACK,
        None,
        None,
        Some("javascript:alert(1)"),
        Err("Redirect URI 'javascript:alert(1)' uses an unsafe scheme.")
    )]
    #[case::web_on_loopback(
        LOOPBACK,
        None,
        Some("web"),
        Some("http://localhost:3000/callback"),
        Err(
            "Redirect URI 'http://localhost:3000/callback' is not allowed for application_type 'web'."
        )
    )]
    #[case::http_elsewhere(&["http://evil.example/cb"], None, None, Some("http://evil.example/cb"), Err("Redirect URI 'http://evil.example/cb' is not allowed for application_type 'None'."))]
    #[case::server_patterns_too(LOOPBACK, Some(&["http://127.0.0.1:*"][..]), None, Some("http://localhost:3000/callback"), Err("Redirect URI 'http://localhost:3000/callback' does not match allowed patterns."))]
    #[case::both_match(LOOPBACK, Some(&["http://localhost:*"][..]), None, Some("http://localhost:3000/callback"), Ok("http://localhost:3000/callback"))]
    #[case::only_uri(WEB, None, Some("web"), None, Ok("https://app.example.com/callback"))]
    #[case::only_uri_normalized(&["HTTPS://App.Example.com"], None, None, None, Ok("https://app.example.com/"))]
    #[case::only_uri_is_a_pattern(
        LOOPBACK,
        None,
        None,
        None,
        Err("redirect_uri must be specified when CIMD redirect_uris uses wildcards.")
    )]
    #[case::several_uris(&["https://a.example/cb", "https://b.example/cb"], None, None, None, Err("redirect_uri must be specified when CIMD lists multiple redirect_uris."))]
    #[case::only_uri_unnormalizable(&["http://exa mple.com/cb"], None, None, None, Err("Invalid CIMD redirect_uri."))]
    #[case::only_uri_outside_patterns(WEB, Some(&["http://localhost:*"][..]), None, None, Err("The CIMD redirect_uri does not match allowed patterns."))]
    #[case::only_uri_wrong_type(&["com.example.app:/cb"], None, Some("web"), None, Err("The CIMD redirect_uri is not allowed for application_type 'web'."))]
    fn redirect_uris_follow_the_document_and_the_server(
        #[case] redirect_uris: &[&str],
        #[case] patterns: Option<&[&str]>,
        #[case] application_type: Option<&str>,
        #[case] requested: Option<&str>,
        #[case] expected: Result<&str, &str>,
    ) {
        let result =
            client(redirect_uris, patterns).validate_redirect_uri(application_type, requested);
        assert_eq!(result, expected.map(str::to_owned).map_err(str::to_owned));
    }
}
