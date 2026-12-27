//! URLs as Python `FastMCP` writes them with pydantic's `AnyHttpUrl`,
//! which parses with the same `url` crate that `reqwest` re-exports.

use reqwest::Url;

use crate::ConfigError;

/// `raw` as pydantic's `AnyHttpUrl` writes it: an http or https URL with
/// its scheme and host in lower case, a default port left out, and an empty
/// path written as `/`.  It returns `None` for anything else.
pub(crate) fn normalize(raw: &str) -> Option<Url> {
    let url = Url::parse(raw.trim()).ok()?;
    let web = matches!(url.scheme(), "http" | "https") && url.has_host();
    web.then_some(url)
}

/// `raw` as protected resource metadata writes it: normalized as
/// [`normalize`] does, but with an empty path kept empty, as the MCP SDK's
/// metadata model serializes it.
pub(crate) fn metadata_url(raw: &str) -> Option<String> {
    let text = normalize(raw)?.to_string();
    let after_scheme = raw.trim().split_once("://").map_or("", |(_, rest)| rest);
    if after_scheme.contains('/') {
        return Some(text);
    }
    // The first `/` after the scheme's is the one normalizing added, since
    // neither user info nor a host holds a bare `/`.
    let (scheme, rest) = text.split_once("://")?;
    Some(format!("{scheme}://{}", rest.replacen('/', "", 1)))
}

/// Checks a configured URL option, so a bad one fails when the provider is
/// built rather than when it serves.
pub(crate) fn check(option: &str, raw: &str) -> Result<(), ConfigError> {
    parse(option, raw).map(drop)
}

fn parse(option: &str, raw: &str) -> Result<Url, ConfigError> {
    normalize(raw)
        .ok_or_else(|| ConfigError::new(format!("{option} {raw:?} is not an http or https URL")))
}

/// The URL of the MCP endpoint at `mcp_path` below `base`, as Python
/// `FastMCP`'s `AuthProvider` builds the resource URL that protected
/// resource metadata advertises: `https://api.example.com` and `/mcp` give
/// `https://api.example.com/mcp`.  An empty `mcp_path` gives `base`
/// itself.  It returns `None` when `base` is not an http or https URL.
pub fn resource_url(base: &str, mcp_path: &str) -> Option<String> {
    let base = normalize(base)?;
    if mcp_path.is_empty() {
        return Some(base.to_string());
    }
    let base = base.as_str().trim_end_matches('/');
    let joined = format!("{base}/{}", mcp_path.trim_start_matches('/'));
    normalize(&joined).map(String::from)
}

/// Checks a base URL, whose path is part of a route path: the server
/// serves the protected resource metadata at a path built from it, and the
/// HTTP router reads a segment that starts with `:` or `*` as a pattern.
fn check_base(option: &str, raw: &str) -> Result<(), ConfigError> {
    let url = parse(option, raw)?;
    if url
        .path()
        .split('/')
        .any(|segment| segment.starts_with([':', '*']))
    {
        return Err(ConfigError::new(format!(
            "{option} {raw:?} has a path segment that starts with : or *, which the HTTP router cannot serve"
        )));
    }
    Ok(())
}

/// The base URLs that every provider takes, which build its resource URL.
#[derive(Clone, Debug, Default)]
pub(crate) struct BaseUrls {
    pub(crate) base_url: Option<String>,
    pub(crate) resource_base_url: Option<String>,
}

impl BaseUrls {
    pub(crate) fn check(&self) -> Result<(), ConfigError> {
        let base = self.base_url.iter().map(|url| ("base_url", url));
        let resource = self
            .resource_base_url
            .iter()
            .map(|url| ("resource_base_url", url));
        base.chain(resource)
            .try_for_each(|(option, url)| check_base(option, url))
    }

    /// The resource URL from `resource_base_url`, or `base_url` when it is
    /// not set.
    pub(crate) fn resource_url(&self, mcp_path: &str) -> Option<String> {
        let base = self.resource_base_url.as_ref().or(self.base_url.as_ref())?;
        resource_url(base, mcp_path)
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    #[rstest]
    #[case::path("https://api.example.com", "/mcp", Some("https://api.example.com/mcp"))]
    #[case::trailing_slash(
        "https://API.example.com:443/v1/",
        "/mcp",
        Some("https://api.example.com/v1/mcp")
    )]
    #[case::no_leading_slash("http://localhost:8000", "mcp", Some("http://localhost:8000/mcp"))]
    #[case::no_path("https://api.example.com", "", Some("https://api.example.com/"))]
    #[case::other_port("http://LOCALHOST:8080/", "/mcp/", Some("http://localhost:8080/mcp/"))]
    #[case::not_http("ftp://example.com", "/mcp", None)]
    #[case::not_a_url("example.com", "/mcp", None)]
    #[case::bad_path(
        "https://api.example.com",
        "/[::1",
        Some("https://api.example.com/[::1")
    )]
    fn resource_urls_join_like_python(
        #[case] base: &str,
        #[case] path: &str,
        #[case] expected: Option<&str>,
    ) {
        assert_eq!(super::resource_url(base, path).as_deref(), expected);
    }

    #[rstest]
    #[case::empty_path("https://auth.example.com", Some("https://auth.example.com"))]
    #[case::root_path("https://auth.example.com/", Some("https://auth.example.com/"))]
    #[case::path(
        "https://auth.example.com/tenant/",
        Some("https://auth.example.com/tenant/")
    )]
    #[case::query(
        "https://Auth.example.com:443?x=1",
        Some("https://auth.example.com?x=1")
    )]
    #[case::not_http("mailto:a@example.com", None)]
    fn metadata_urls_keep_an_empty_path(#[case] raw: &str, #[case] expected: Option<&str>) {
        assert_eq!(super::metadata_url(raw).as_deref(), expected);
    }
}
