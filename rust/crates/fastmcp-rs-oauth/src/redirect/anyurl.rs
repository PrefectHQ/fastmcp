//! URLs written the way pydantic's `AnyUrl` writes them.  pydantic-core
//! parses with the `url` crate, so `url::Url` gives the same normalization:
//! the WHATWG URL Standard's, which is also how a browser reads a redirect's
//! `Location`.
//!
//! The two agree only while they use the same `url` release.  pydantic-core
//! 2.50.5, which Python `FastMCP` 4.2.8 installs, builds `url` 2.5.8; 2.5.9
//! also percent-encodes `^` in a special-scheme path and refuses a URL such
//! as `myapp://h:3000\x` whose port is followed by a backslash.

use url::Url;

/// The text pydantic puts before the parser's reason in its error message.
const INVALID: &str = "Input should be a valid URL, ";

/// The most characters a URL may have.  Python's `AnyUrl` has no limit,
/// but a redirect URI is matched against patterns at a cost of its length
/// times theirs, and no client needs a longer one.
pub(crate) const MAX_URL_LENGTH: usize = 2048;

/// `str(AnyUrl(raw))`: `raw` normalized as pydantic writes it, which gives a
/// special-scheme URL with an empty path the path `/`.
///
/// # Errors
///
/// Returns pydantic's error message when `raw` is no URL, such as
/// `"Input should be a valid URL, relative URL without a base"`.
pub fn normalize_url(raw: &str) -> Result<String, String> {
    parse(raw).map(String::from)
}

/// `raw` normalized as a pydantic model with `url_preserve_empty_path=True`
/// writes it, as the MCP SDK's client metadata models do: like
/// [`normalize_url`], except that a special-scheme URL whose path was empty
/// keeps it empty, so `http://localhost:3000` stays as it is.
///
/// # Errors
///
/// Returns pydantic's error message when `raw` is no URL, as
/// [`normalize_url`] does.
pub fn normalize_url_preserving_empty_path(raw: &str) -> Result<String, String> {
    let url = parse(raw)?;
    if !(url.path() == "/" && url.is_special() && path_was_empty(raw)) {
        return Ok(url.into());
    }
    // The path is the single `/` that parsing added; every other part of
    // the serialization stays as it was.
    let text = url.as_str();
    let path_start = url[..url::Position::BeforePath].len();
    let before = text.get(..path_start).unwrap_or(text);
    let after = text.get(path_start + 1..).unwrap_or("");
    Ok(format!("{before}{after}"))
}

/// pydantic-core's `need_to_preserve_empty_path`: whether the text after
/// the scheme's `:` and any slashes reaches a `?`, a `#`, or its end before
/// it reaches a `/` that starts a path.
fn path_was_empty(raw: &str) -> bool {
    let after_scheme = raw.split_once(':').map_or("", |(_, rest)| rest);
    let authority_on = after_scheme.trim_start_matches('/');
    authority_on
        .find(['/', '?', '#'])
        .is_none_or(|i| authority_on.as_bytes().get(i) != Some(&b'/'))
}

/// pydantic-core's `parse_url`: an empty string is refused before the
/// parser sees it, and the parser's reason follows pydantic's preamble.  A
/// URL longer than [`MAX_URL_LENGTH`] is refused with the message pydantic
/// gives for its `max_length` constraint.
fn parse(raw: &str) -> Result<Url, String> {
    if raw.is_empty() {
        return Err(format!("{INVALID}input is empty"));
    }
    if raw.chars().nth(MAX_URL_LENGTH).is_some() {
        return Err(format!(
            "URL should have at most {MAX_URL_LENGTH} characters"
        ));
    }
    Url::parse(raw).map_err(|error| format!("{INVALID}{error}"))
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::{normalize_url, normalize_url_preserving_empty_path};

    /// A URL of `length` characters.
    fn url_of(length: usize) -> String {
        let prefix = "https://a.example/";
        format!("{prefix}{}", "a".repeat(length - prefix.len()))
    }

    #[rstest]
    #[case::the_longest(url_of(2048), true)]
    #[case::one_too_long(url_of(2049), false)]
    #[case::multibyte_within_the_limit(format!("https://a.example/{}", "\u{E9}".repeat(2030)), true)]
    fn a_url_is_at_most_2048_characters(#[case] raw: String, #[case] accepted: bool) {
        let refusal = Err("URL should have at most 2048 characters".to_owned());
        for normalize in [normalize_url, normalize_url_preserving_empty_path] {
            assert_eq!(normalize(&raw) != refusal, accepted);
        }
    }
}
