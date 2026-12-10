//! URI templates and the [`Params`] they extract from a URI.
//!
//! A template supports two forms of variable: `{name}` matches one path
//! segment, and `{name*}` matches across `/`.  Query expressions such as
//! `{?a,b}` are not supported.

use std::{fmt::Display, str::FromStr};

use crate::{ProtocolError, resources::ResourceError};

const UNOPENED: &str = "a `}` has no matching `{`";
const UNCLOSED: &str = "a `{` has no matching `}`";
const UNSUPPORTED: &str = "a variable must be {name} or {name*}, with a name of letters, \
     digits, `_`, and `-`; query expressions such as {?a,b} are not supported";
const REPEATED: &str = "a variable appears more than once";

/// One piece of a parsed URI template.  The `#[resource]` attribute emits
/// these, having parsed the template at compile time.
#[doc(hidden)]
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Part {
    /// Text that the URI must contain as written.
    Literal(String),
    /// A variable: `{name}`, or `{name*}` when `path` is true.
    Variable {
        /// The variable's name.
        name: String,
        /// Whether the value may contain `/`.
        path: bool,
    },
}

/// A URI template that [`Resource::new`](crate::resources::Resource::new)
/// cannot use.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
#[error("invalid URI template {template:?}: {reason}")]
pub struct TemplateError {
    template: String,
    reason: &'static str,
}

/// A parsed URI template.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct Template {
    parts: Vec<Part>,
    /// Whether the template has a literal `?` or `#`.  Without one, a URI's
    /// query and fragment are removed before matching, as Python does.
    has_query: bool,
}

impl Template {
    /// The template in `source`, or `None` when `source` has no `{` and so
    /// is a fixed URI.
    pub(crate) fn parse(source: &str) -> Result<Option<Template>, TemplateError> {
        if !source.contains('{') {
            return Ok(None);
        }
        match parts(source) {
            Ok(parts) => Ok(Some(Template::from_parts(parts))),
            Err(reason) => Err(TemplateError {
                template: source.to_owned(),
                reason,
            }),
        }
    }

    pub(crate) fn from_parts(parts: Vec<Part>) -> Template {
        let has_query = parts
            .iter()
            .any(|part| matches!(part, Part::Literal(text) if text.contains(['?', '#'])));
        Template { parts, has_query }
    }

    /// The parameters of `uri`, or `None` when it does not match.  A value
    /// that is not valid percent-encoded UTF-8, or that fails the traversal
    /// screen, is an invalid-params error.  `exempt` names the variables
    /// that skip the screen.
    pub(crate) fn params(
        &self,
        source: &str,
        uri: &str,
        exempt: &[String],
    ) -> Option<Result<Params, ProtocolError>> {
        let uri = if self.has_query {
            uri
        } else {
            uri.split(['?', '#']).next().unwrap_or(uri)
        };
        let mut captured = Vec::new();
        if !capture(&self.parts, uri, &mut captured) {
            return None;
        }
        let variables = self.parts.iter().filter_map(|part| match part {
            Part::Variable { name, path } => Some((name, *path)),
            Part::Literal(_) => None,
        });
        let values = variables
            .zip(captured)
            .map(|((name, path), raw)| screen(source, name, path, raw, exempt))
            .collect::<Result<Vec<_>, _>>();
        Some(values.map(|values| Params { values }))
    }
}

/// The parts of a template that contains at least one `{`.
fn parts(source: &str) -> Result<Vec<Part>, &'static str> {
    let mut parts = Vec::new();
    let mut rest = source;
    while let Some(start) = rest.find(['{', '}']) {
        if rest[start..].starts_with('}') {
            return Err(UNOPENED);
        }
        let end = start + rest[start..].find('}').ok_or(UNCLOSED)?;
        literal(&mut parts, &rest[..start]);
        parts.push(variable(&rest[start + 1..end])?);
        rest = &rest[end + 1..];
    }
    literal(&mut parts, rest);
    let mut names: Vec<&str> = parts.iter().filter_map(Part::name).collect();
    names.sort_unstable();
    let count = names.len();
    names.dedup();
    if names.len() < count {
        return Err(REPEATED);
    }
    Ok(parts)
}

fn literal(parts: &mut Vec<Part>, text: &str) {
    if !text.is_empty() {
        parts.push(Part::Literal(text.to_owned()));
    }
}

fn variable(expression: &str) -> Result<Part, &'static str> {
    let (name, path) = match expression.strip_suffix('*') {
        Some(name) => (name, true),
        None => (expression, false),
    };
    let valid = |c: char| c.is_ascii_alphanumeric() || c == '_' || c == '-';
    if name.is_empty() || !name.chars().all(valid) {
        return Err(UNSUPPORTED);
    }
    Ok(Part::Variable {
        name: name.to_owned(),
        path,
    })
}

impl Part {
    fn name(&self) -> Option<&str> {
        match self {
            Part::Variable { name, .. } => Some(name),
            Part::Literal(_) => None,
        }
    }
}

/// Matches `uri` against `parts`, pushing each variable's raw value onto
/// `captured`.  A variable tries its longest value first and gives back
/// characters until the rest of the template matches.
fn capture<'a>(parts: &[Part], uri: &'a str, captured: &mut Vec<&'a str>) -> bool {
    match parts.split_first() {
        None => uri.is_empty(),
        Some((Part::Literal(text), rest)) => uri
            .strip_prefix(text.as_str())
            .is_some_and(|tail| capture(rest, tail, captured)),
        Some((Part::Variable { path, .. }, rest)) => {
            let limit = if *path {
                uri.len()
            } else {
                uri.find('/').unwrap_or(uri.len())
            };
            (1..=limit)
                .rev()
                .filter(|&end| uri.is_char_boundary(end))
                .any(|end| {
                    captured.push(&uri[..end]);
                    let matched = capture(rest, &uri[end..], captured);
                    if !matched {
                        captured.pop();
                    }
                    matched
                })
        }
    }
}

/// The decoded value of one variable, checked by the traversal screen
/// unless the variable is exempt.  The screen runs on the decoded text,
/// which is what the handler parses, so an encoded `%2E%2E` or `%2F` is
/// caught too.
fn screen(
    source: &str,
    name: &str,
    path: bool,
    raw: &str,
    exempt: &[String],
) -> Result<(String, String), ProtocolError> {
    let Some(value) = percent_decode(raw) else {
        return Err(ProtocolError::invalid_params(format!(
            "the value of {name} in {source} is not valid percent-encoded UTF-8"
        )));
    };
    let screened = !exempt.iter().any(|exempt| exempt == name);
    if screened && (climbs(&value) || (!path && value.contains('/'))) {
        return Err(ProtocolError::invalid_params(format!(
            "the value of {name} in {source} failed the path traversal check"
        )));
    }
    Ok((name.to_owned(), value))
}

/// Whether `value`, read as a relative path, climbs above where it starts.
/// `a/../b` stays inside and passes; `a/../../b` does not.  This is the
/// check in the Python MCP SDK, which treats `\` as a separator too.
fn climbs(value: &str) -> bool {
    let mut depth = 0_usize;
    for segment in value.split(['/', '\\']) {
        match segment {
            ".." if depth == 0 => return true,
            ".." => depth -= 1,
            "" | "." => {}
            _ => depth += 1,
        }
    }
    false
}

/// `text` with each `%XX` replaced by its byte, or `None` when an escape is
/// malformed or the bytes are not UTF-8.
fn percent_decode(text: &str) -> Option<String> {
    let mut bytes = Vec::with_capacity(text.len());
    let mut rest = text.as_bytes();
    while let Some((&byte, tail)) = rest.split_first() {
        if byte == b'%' {
            let hex = std::str::from_utf8(tail.get(..2)?).ok()?;
            bytes.push(u8::from_str_radix(hex, 16).ok()?);
            rest = &tail[2..];
        } else {
            bytes.push(byte);
            rest = tail;
        }
    }
    String::from_utf8(bytes).ok()
}

/// The values a URI supplies for a template's variables, percent-decoded.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Params {
    values: Vec<(String, String)>,
}

impl Params {
    /// The decoded value of the variable `name`.
    pub fn get(&self, name: &str) -> Option<&str> {
        let value = self.values.iter().find(|(n, _)| n == name);
        value.map(|(_, value)| value.as_str())
    }

    /// The value of the variable `name`, parsed with [`FromStr`].
    ///
    /// # Errors
    ///
    /// Returns an invalid-params error when the URI has no such variable or
    /// the value does not parse.
    pub fn parse<T: FromStr>(&self, name: &str) -> Result<T, ResourceError>
    where
        T::Err: Display,
    {
        let value = self.require(name)?;
        value
            .parse::<T>()
            .map_err(|error| unparsable(name, value, &error.to_string()))
    }

    fn require(&self, name: &str) -> Result<&str, ResourceError> {
        match self.get(name) {
            Some(value) => Ok(value),
            None => Err(ResourceError::invalid_params(format!(
                "the URI has no value for {name}"
            ))),
        }
    }
}

fn unparsable(name: &str, value: &str, error: &str) -> ResourceError {
    ResourceError::invalid_params(format!(
        "the value {value:?} of {name} is not valid: {error}"
    ))
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::{Params, Part, Template, climbs, percent_decode};

    fn literal(text: &str) -> Part {
        Part::Literal(text.to_owned())
    }

    fn variable(name: &str, path: bool) -> Part {
        Part::Variable {
            name: name.to_owned(),
            path,
        }
    }

    #[rstest]
    #[case::fixed("config://app", None)]
    #[case::segment("users://{id}/profile", Some(vec![literal("users://"), variable("id", false), literal("/profile")]))]
    #[case::path("docs://{path*}", Some(vec![literal("docs://"), variable("path", true)]))]
    #[case::hyphen("git://{git-ref}", Some(vec![literal("git://"), variable("git-ref", false)]))]
    #[case::adjacent("{a}{b}", Some(vec![variable("a", false), variable("b", false)]))]
    fn templates_parse(#[case] source: &str, #[case] parts: Option<Vec<Part>>) {
        assert_eq!(
            Template::parse(source).unwrap(),
            parts.map(Template::from_parts)
        );
    }

    #[rstest]
    #[case::query(
        "items://{id}{?limit}",
        "query expressions such as {?a,b} are not supported"
    )]
    #[case::reserved("items://{+id}", "query expressions such as {?a,b} are not supported")]
    #[case::list("items://{a,b}", "query expressions such as {?a,b} are not supported")]
    #[case::empty("items://{}", "query expressions such as {?a,b} are not supported")]
    #[case::unclosed("items://{id", "a `{` has no matching `}`")]
    #[case::unopened("items://{id}/}", "a `}` has no matching `{`")]
    #[case::repeated("items://{id}/{id}", "a variable appears more than once")]
    fn bad_templates_are_rejected(#[case] source: &str, #[case] reason: &str) {
        let error = Template::parse(source).unwrap_err().to_string();

        assert!(error.ends_with(reason), "{error}");
    }

    fn params(source: &str, uri: &str, exempt: &[&str]) -> Option<Result<Vec<String>, i32>> {
        let template = Template::parse(source).unwrap().unwrap();
        let exempt: Vec<String> = exempt.iter().map(|&name| name.to_owned()).collect();
        let params = template.params(source, uri, &exempt)?;
        Some(
            params
                .map(|params| params.values.into_iter().map(|(_, v)| v).collect())
                .map_err(|error| error.code()),
        )
    }

    #[rstest]
    #[case::segment("users://{id}/profile", "users://7/profile", &[], Some(Ok(vec!["7".to_owned()])))]
    #[case::segment_stops_at_slash("users://{id}", "users://7/8", &[], None)]
    #[case::empty_value("users://{id}/profile", "users:///profile", &[], None)]
    #[case::wrong_literal("users://{id}/profile", "users://7/posts", &[], None)]
    #[case::trailing_text("users://{id}", "groups://7", &[], None)]
    #[case::path("docs://{path*}", "docs://a/b/c.md", &[], Some(Ok(vec!["a/b/c.md".to_owned()])))]
    #[case::backtracks("docs://{path*}/raw", "docs://a/b/raw", &[], Some(Ok(vec!["a/b".to_owned()])))]
    #[case::adjacent("{a}{b}", "xy", &[], Some(Ok(vec!["x".to_owned(), "y".to_owned()])))]
    #[case::decoded("users://{name}", "users://J%C3%BCrgen%20M", &[], Some(Ok(vec!["Jürgen M".to_owned()])))]
    #[case::multibyte("users://{name}", "users://é", &[], Some(Ok(vec!["é".to_owned()])))]
    #[case::query_on_segment("notes://{id}", "notes://a?x=1#top", &[], Some(Ok(vec!["a".to_owned()])))]
    #[case::query_on_path("docs://{path*}", "docs://a/b?x=1", &[], Some(Ok(vec!["a/b".to_owned()])))]
    #[case::literal_query_kept("search://q?term={term}", "search://q?term=rust", &[], Some(Ok(vec!["rust".to_owned()])))]
    #[case::bad_escape("users://{id}", "users://%zz", &[], Some(Err(-32602)))]
    #[case::short_escape("users://{id}", "users://a%2", &[], Some(Err(-32602)))]
    #[case::not_utf8("users://{id}", "users://%FF", &[], Some(Err(-32602)))]
    #[case::dot_dot("docs://{path*}", "docs://../etc/passwd", &[], Some(Err(-32602)))]
    #[case::encoded_dot_dot("docs://{path*}", "docs://a/%2E%2E/%2e%2e/b", &[], Some(Err(-32602)))]
    #[case::inner_dot_dot("docs://{path*}", "docs://a/../b", &[], Some(Ok(vec!["a/../b".to_owned()])))]
    #[case::encoded_slash("users://{id}", "users://a%2Fb", &[], Some(Err(-32602)))]
    #[case::segment_dot_dot("users://{id}", "users://..", &[], Some(Err(-32602)))]
    #[case::exempt("git://{range}", "git://..%2Fmain", &["range"], Some(Ok(vec!["../main".to_owned()])))]
    #[case::other_exempt("git://{range}", "git://..", &["other"], Some(Err(-32602)))]
    fn uris_match_templates(
        #[case] source: &str,
        #[case] uri: &str,
        #[case] exempt: &[&str],
        #[case] values: Option<Result<Vec<String>, i32>>,
    ) {
        assert_eq!(params(source, uri, exempt), values);
    }

    #[rstest]
    #[case::plain("a/b", false)]
    #[case::inside("a/../b", false)]
    #[case::dots("./a/./b", false)]
    #[case::version("1.0..2.0", false)]
    #[case::leading("../a", true)]
    #[case::escapes("a/../../b", true)]
    #[case::backslash("a\\..\\..\\b", true)]
    #[case::alone("..", true)]
    fn climbing_is_counted_by_depth(#[case] value: &str, #[case] climbs_out: bool) {
        assert_eq!(climbs(value), climbs_out);
    }

    #[test]
    fn decoding_keeps_unescaped_text() {
        assert_eq!(percent_decode("a+b%41"), Some("a+bA".to_owned()));
    }

    fn sample() -> Params {
        Params {
            values: vec![("id".to_owned(), "7".to_owned())],
        }
    }

    #[rstest]
    #[case::parses("id", Ok(7))]
    #[case::missing("other", Err("the URI has no value for other (-32602)".to_owned()))]
    fn params_parse_with_from_str(#[case] name: &str, #[case] parsed: Result<u32, String>) {
        assert_eq!(
            sample()
                .parse::<u32>(name)
                .map_err(|e| e.into_protocol(false).to_string()),
            parsed
        );
    }

    #[test]
    fn a_value_that_does_not_parse_is_invalid_params() {
        let error = sample().parse::<bool>("id").unwrap_err();

        assert_eq!(
            error.into_protocol(false).to_string(),
            "the value \"7\" of id is not valid: provided string was not `true` or `false` (-32602)"
        );
    }
}
