//! Where RFC 9728 puts a protected resource's metadata.

/// The well-known path segment that RFC 9728 inserts before a resource's
/// path.
const WELL_KNOWN: &str = "/.well-known/oauth-protected-resource";

/// The RFC 9728 metadata URL of the resource at `resource_url`, with
/// `/.well-known/oauth-protected-resource` inserted between its host and
/// its path, as Python's `build_resource_metadata_url` builds it:
/// `https://api.example.com/mcp` has its metadata at
/// `https://api.example.com/.well-known/oauth-protected-resource/mcp`.  A
/// query or fragment is dropped.  It returns `None` for a URL that is not
/// absolute.
pub fn protected_resource_metadata_url(resource_url: &str) -> Option<String> {
    let uri: http::Uri = resource_url.trim().parse().ok()?;
    let (scheme, authority) = (uri.scheme_str()?, uri.authority()?);
    let path = match uri.path() {
        "/" => "",
        path => path,
    };
    Some(format!("{scheme}://{authority}{WELL_KNOWN}{path}"))
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::protected_resource_metadata_url;

    #[rstest]
    #[case::path(
        "https://api.example.com/mcp",
        Some("https://api.example.com/.well-known/oauth-protected-resource/mcp")
    )]
    #[case::nested(
        "https://api.example.com/v1/mcp",
        Some("https://api.example.com/.well-known/oauth-protected-resource/v1/mcp")
    )]
    #[case::root(
        "https://api.example.com/",
        Some("https://api.example.com/.well-known/oauth-protected-resource")
    )]
    #[case::no_path(
        "https://api.example.com",
        Some("https://api.example.com/.well-known/oauth-protected-resource")
    )]
    #[case::port_and_query(
        "http://localhost:8000/mcp?x=1",
        Some("http://localhost:8000/.well-known/oauth-protected-resource/mcp")
    )]
    #[case::relative("/mcp", None)]
    #[case::not_a_url("https://exa mple.com/", None)]
    fn the_metadata_url_inserts_the_well_known_path(
        #[case] resource: &str,
        #[case] expected: Option<&str>,
    ) {
        assert_eq!(
            protected_resource_metadata_url(resource).as_deref(),
            expected
        );
    }
}
