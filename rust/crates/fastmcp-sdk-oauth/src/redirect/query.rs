//! The redirects an authorization server sends back to a client: a redirect
//! URI with response parameters added to its query.
//!
//! Each function splits its URL as `urlparse` does but without the checks
//! that make `urlparse` raise `ValueError` (unbalanced brackets, for one):
//! these functions build redirects to URIs that were already validated, so
//! where Python would raise on an invalid URI they add the parameters to the
//! URI as split.

use super::pyurl::split;
use super::quote::{parse_qs, unquote, urlencode};

/// The error [`build_client_redirect`] returns when `params` holds `iss`,
/// which it takes as its own argument so that it has one source.
#[derive(Debug, Clone, Copy, PartialEq, Eq, thiserror::Error)]
#[error("params must not include 'iss' -- pass it via the 'iss' keyword")]
pub struct InvalidParams;

/// `url` with its query replaced by `query`.  Python `FastMCP`'s
/// `_set_query`: `urlunparse` writes `myapp://` back as `myapp:`, and
/// `myapp:///callback` as `myapp:/callback`, so an empty `//` authority
/// that `url` had is put back.
fn set_query(url: &str, query: &str) -> String {
    let mut parts = split(url);
    query.clone_into(&mut parts.query);
    let result = parts.unparse();
    let prefix = format!("{}://", parts.scheme);
    let url_prefix: String = url.chars().take(prefix.chars().count()).collect();
    if parts.netloc.is_empty()
        && url_prefix.to_lowercase() == prefix
        && !result.starts_with(&prefix)
    {
        let after_colon = result.get(parts.scheme.len() + 1..).unwrap_or_default();
        return format!("{prefix}{after_colon}");
    }
    result
}

/// The query segments of `url`, split at `&`, none for an empty query.
fn segments(url: &str) -> Vec<String> {
    let query = split(url).query;
    if query.is_empty() {
        return Vec::new();
    }
    query.split('&').map(String::from).collect()
}

/// Whether a query segment's name, percent-decoded, is `key`.
fn segment_is(segment: &str, key: &str) -> bool {
    let name = segment.split_once('=').map_or(segment, |(name, _)| name);
    unquote(name) == key
}

/// Python `FastMCP`'s `add_query_params`: `params` encoded with `urlencode`
/// and appended to `url`'s query, whose existing bytes stay exactly as they
/// were, so a valueless `?flag` or a non-UTF-8 `%FF` survives.
pub fn add_query_params(url: &str, params: &[(&str, &str)]) -> String {
    let existing = split(url).query;
    let added = urlencode(params);
    let query = if existing.is_empty() {
        added
    } else {
        format!("{existing}&{added}")
    };
    set_query(url, &query)
}

/// Python `FastMCP`'s `replace_query_param`: the first segment named `key`
/// replaced by `key=value`, or `key=value` appended when there is none.
/// Every other segment stays byte for byte.
fn replace_query_param(url: &str, key: &str, value: &str) -> String {
    let mut segments = segments(url);
    let encoded = urlencode(&[(key, value)]);
    match segments.iter_mut().find(|segment| segment_is(segment, key)) {
        Some(segment) => *segment = encoded,
        None => segments.push(encoded),
    }
    set_query(url, &segments.join("&"))
}

/// Python `FastMCP`'s `_drop_repeated_query_param`: only the first segment
/// named `key` kept, since RFC 6749 section 3.1 allows a response parameter
/// once.
fn drop_repeated_query_param(url: &str, key: &str) -> String {
    let mut seen = false;
    let kept: Vec<String> = segments(url)
        .into_iter()
        .filter(|segment| {
            let repeat = seen && segment_is(segment, key);
            seen |= segment_is(segment, key);
            !repeat
        })
        .collect();
    set_query(url, &kept.join("&"))
}

/// Python `FastMCP`'s `build_client_redirect`: the redirect the
/// authorization endpoint sends a client, with each of `params` and then
/// `iss` (RFC 9207) set exactly once.  A parameter the redirect URI already
/// carries is overwritten in place and its repeats dropped, since RFC 6749
/// section 3.1 forbids a response parameter more than once; the other bytes
/// of the query stay as they were.
///
/// # Errors
///
/// Returns [`InvalidParams`] when `params` holds `iss`, which Python
/// refuses with `ValueError` so that the issuer has one source.
pub fn build_client_redirect(
    url: &str,
    params: &[(&str, &str)],
    iss: &str,
) -> Result<String, InvalidParams> {
    if params.iter().any(|(key, _)| *key == "iss") {
        return Err(InvalidParams);
    }
    let all = params.iter().copied().chain([("iss", iss)]);
    Ok(all.fold(url.to_owned(), |url, (key, value)| {
        drop_repeated_query_param(&replace_query_param(&url, key, value), key)
    }))
}

/// The MCP SDK's `construct_redirect_uri`: `base` with its query read by
/// `parse_qs`, which drops valueless pairs and groups repeated names, then
/// `params` with a value appended, and the whole query encoded again with
/// `urlencode`.
pub fn construct_redirect_uri(base: &str, params: &[(&str, Option<&str>)]) -> String {
    let mut parts = split(base);
    let mut query = parse_qs(&parts.query);
    query.extend(
        params
            .iter()
            .filter_map(|&(key, value)| Some((key.to_owned(), value?.to_owned()))),
    );
    parts.query = urlencode(&query);
    parts.unparse()
}
