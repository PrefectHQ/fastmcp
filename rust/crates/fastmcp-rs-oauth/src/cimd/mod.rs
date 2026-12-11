//! Client ID metadata documents
//! (draft-parecki-oauth-client-id-metadata-document): the port of Python
//! `FastMCP`'s `fastmcp.server.auth.cimd`.
//!
//! A client that has no registration names an https URL as its client ID.
//! The server fetches the JSON document at that URL, through the SSRF-safe
//! [`fastmcp_auth::ssrf::Fetcher`], checks it, and treats the client as
//! the document describes it.  A [`CimdClientManager`] fetches and caches
//! the documents, builds the client the rest of the server sees, and checks
//! the RFC 7523 `private_key_jwt` assertions of clients whose documents
//! publish keys.

mod assertion;
mod cache;
mod clock;
mod document;
mod fetcher;
mod jwk;
mod limits;
mod manager;
mod python;
mod redirect;
#[cfg(test)]
mod server_tests;
#[cfg(test)]
mod testing;

pub use self::{
    document::{CimdDocument, InvalidDocument},
    manager::{CimdClientManager, CimdClientManagerBuilder},
    redirect::CimdClient,
};

/// Whether `client_id` is a client ID metadata document URL: `https`, with
/// a host and a path other than `/`, as Python's `urlparse` splits it.  It
/// is Python `FastMCP`'s `CIMDFetcher.is_cimd_client_id`, except that it
/// also refuses what the draft says a client ID URL must not have, which
/// Python accepts: a user or password, a fragment, and a `.` or `..` path
/// segment.  A user in the URL would let
/// `https://bank.example@evil.example/c.json` show the bank's name on a
/// consent page for a document that evil.example serves.
///
/// ```
/// use fastmcp_oauth::cimd::is_cimd_client_id;
///
/// assert!(is_cimd_client_id("https://app.example.com/oauth/client.json"));
/// assert!(!is_cimd_client_id("https://app.example.com/"));
/// assert!(!is_cimd_client_id("https://bank.example@evil.example/c.json"));
/// assert!(!is_cimd_client_id("3f1c9a52-7d1e-4c55-9a8e-0b6f2d7e8c11"));
/// ```
pub fn is_cimd_client_id(client_id: &str) -> bool {
    python::urlparse(client_id).is_ok_and(|url| {
        url.scheme == "https"
            && !url.netloc.is_empty()
            && !url.netloc.contains('@')
            && !client_id.contains('#')
            && !matches!(url.path.as_str(), "" | "/")
            && !url.path.split('/').any(is_dot_segment)
    })
}

/// Whether a path segment is `.` or `..`, written plainly or
/// percent-encoded, as the URL Standard reads it.
fn is_dot_segment(segment: &str) -> bool {
    matches!(
        segment.to_ascii_lowercase().as_str(),
        "." | ".." | "%2e" | ".%2e" | "%2e." | "%2e%2e"
    )
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::is_cimd_client_id;

    #[rstest]
    #[case::document("https://client.example.com/oauth/metadata.json", true)]
    #[case::upper_case_scheme("HTTPS://client.example.com/m", true)]
    #[case::root("https://client.example.com/", false)]
    #[case::no_path("https://client.example.com", false)]
    #[case::params_only("https://client.example.com/;v=1", false)]
    #[case::http("http://client.example.com/m", false)]
    #[case::no_host("https:///m", false)]
    #[case::bad_brackets("https://[::1/m", false)]
    #[case::empty("", false)]
    #[case::user("https://bank.example@evil.example/c.json", false)]
    #[case::user_and_password("https://u:p@client.example.com/c.json", false)]
    #[case::fragment("https://client.example.com/c.json#x", false)]
    #[case::empty_fragment("https://client.example.com/c.json#", false)]
    #[case::dot("https://client.example.com/./c.json", false)]
    #[case::dot_dot("https://client.example.com/a/../c.json", false)]
    #[case::encoded_dot_dot("https://client.example.com/a/%2E%2e/c.json", false)]
    #[case::encoded_half("https://client.example.com/a/.%2e", false)]
    #[case::dots_in_a_name("https://client.example.com/a/..c.json", true)]
    fn a_client_id_is_a_document_url_when_https_with_a_path(
        #[case] client_id: &str,
        #[case] expected: bool,
    ) {
        assert_eq!(is_cimd_client_id(client_id), expected);
    }
}
