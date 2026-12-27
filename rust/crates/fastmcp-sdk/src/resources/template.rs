//! URI templates and the [`Params`] they extract from a URI.
//!
//! A template supports two forms of variable: `{name}` matches one path
//! segment, and `{name*}` matches across `/`.  Query expressions such as
//! `{?a,b}` are not supported.

use std::{fmt::Display, str::FromStr};

use regex::Regex;

use super::{
    Resource,
    uri_template::{self, Part},
};
use crate::{
    Context, ProtocolError,
    completion::{self, Completer, CompletionRequest, IntoCompletion},
    resources::ResourceError,
};

/// A URI template that [`Resource::new`](crate::resources::Resource::new)
/// cannot use.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
#[error("invalid URI template {template:?}: {reason}")]
pub struct TemplateError {
    template: String,
    reason: &'static str,
}

/// A parsed URI template, compiled to a regular expression.  The `regex`
/// crate matches in time linear in the URI's length, so a URI built to make
/// a backtracking matcher try every split of every variable costs no more
/// than any other.
#[derive(Clone, Debug)]
pub(crate) struct Template {
    parts: Vec<Part>,
    pattern: Regex,
    /// Whether the template has a literal `?` or `#`.  Without one, a URI's
    /// query and fragment are removed before matching, as Python does.
    has_query: bool,
}

impl Template {
    /// The template in `source`, or `None` when `source` has no `{` and so
    /// is a fixed URI.
    pub(crate) fn parse(source: &str) -> Result<Option<Template>, TemplateError> {
        match uri_template::parse(source) {
            Ok(parts) => Ok(parts.map(Template::from_parts)),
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
        let pattern = compile(&parts);
        Template {
            parts,
            pattern,
            has_query,
        }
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
        let groups = self.pattern.captures(uri)?;
        let variables = self.parts.iter().filter_map(|part| match part {
            Part::Variable { name, path } => Some((name, *path)),
            Part::Literal(_) => None,
        });
        let captured = groups.iter().skip(1).flatten();
        let values = variables
            .zip(captured)
            .map(|((name, path), raw)| screen(source, name, path, raw.as_str(), exempt))
            .collect::<Result<Vec<_>, _>>();
        Some(values.map(|values| Params { values }))
    }
}

impl Template {
    /// Whether the template has the variable `name`, with `-` and `_`
    /// counted as the same, as the traversal screen's exemptions are.
    pub(crate) fn has_variable(&self, name: &str) -> bool {
        uri_template::variables(&self.parts)
            .into_iter()
            .any(|variable| same_name(variable, name))
    }
}

impl Template {
    /// The names of the template's variables, in order.
    fn variables(&self) -> Vec<&str> {
        uri_template::variables(&self.parts)
    }
}

impl Resource {
    /// Completes the template variable named `variable`: while a user
    /// types its value, a client asks for candidates with
    /// `completion/complete`, and `completer` answers with the ones that
    /// match the [`value`](CompletionRequest::value) so far.  It may use
    /// the other variables the user has already chosen, in
    /// [`arguments`](CompletionRequest::arguments).
    ///
    /// The completer returns a list of strings or a
    /// [`Completion`](crate::completion::Completion), and a response holds
    /// at most 100 values.  Registering a resource that completes a
    /// variable its URI does not have, including any fixed resource, logs
    /// a warning.
    #[must_use]
    pub fn complete<F, Fut, R>(mut self, variable: impl Into<String>, completer: F) -> Resource
    where
        F: Fn(Context, CompletionRequest) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = R> + Send + 'static,
        R: IntoCompletion,
    {
        self.completers
            .insert(variable.into(), completion::completer(completer));
        self
    }

    pub(crate) fn completer(&self, variable: &str) -> Option<Completer> {
        self.completers.get(variable)
    }

    pub(super) fn completes(&self) -> bool {
        !self.completers.is_empty()
    }

    /// Warns about each variable that has a completer but that the URI
    /// does not have, which no client can ask about.
    pub(super) fn warn_undeclared_completers(&self) {
        let declared = self.template.as_ref().map(Template::variables);
        for variable in self.completers.undeclared(&declared.unwrap_or_default()) {
            tracing::warn!(
                uri = self.uri,
                variable,
                "the resource completes a variable its URI does not have"
            );
        }
    }
}

impl PartialEq for Template {
    fn eq(&self, other: &Template) -> bool {
        self.parts == other.parts
    }
}

/// The anchored pattern for `parts`: each literal escaped, `{name}` as one
/// or more characters other than `/`, and `{name*}` as one or more of any
/// character.  Both are greedy, so a variable takes the longest value that
/// lets the rest of the template match, as a backtracking matcher would.
#[expect(
    clippy::expect_used,
    reason = "the parser caps a template at 8 KiB, and the pattern of escaped literals and \
              ungrouped classes it compiles to stays far below the regex size limit"
)]
fn compile(parts: &[Part]) -> Regex {
    let mut pattern = String::from("^");
    for part in parts {
        match part {
            Part::Literal(text) => pattern.push_str(&regex::escape(text)),
            Part::Variable { path: false, .. } => pattern.push_str("([^/]+)"),
            Part::Variable { path: true, .. } => pattern.push_str("((?s:.+))"),
        }
    }
    pattern.push('$');
    Regex::new(&pattern).expect("a URI template compiles to a valid pattern")
}

/// The decoded value of one variable, checked by the traversal screen
/// unless the variable is exempt.  The screen runs on the decoded text,
/// which is what the handler parses, so an encoded `%2E%2E`, `%2F`, or
/// `%00` is caught too.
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
    let screened = !exempt.iter().any(|exempt| same_name(exempt, name));
    if screened && unsafe_path(&value, path) {
        return Err(ProtocolError::invalid_params(format!(
            "the value of {name} in {source} failed the path traversal check"
        )));
    }
    Ok((name.to_owned(), value))
}

/// Whether two variable names match, counting `-` and `_` as the same, as
/// Python does for its exemptions.
fn same_name(a: &str, b: &str) -> bool {
    a.replace('-', "_") == b.replace('-', "_")
}

/// Whether a decoded value fails the screen that the Python port applies: a
/// NUL byte, a `..` that climbs above its start, or an absolute path.  A
/// `{name}` value also fails when it contains `/`.
fn unsafe_path(value: &str, path: bool) -> bool {
    value.contains('\0') || climbs(value) || absolute(value) || (!path && value.contains('/'))
}

/// Whether `value` is an absolute path on a common platform: `/a`, `\a`,
/// `\\host\share`, or a Windows drive such as `C:`, `C:\a`, or the
/// drive-relative `C:a`.  This is the Python MCP SDK's check, so like it, a
/// value such as `x:y` fails.
fn absolute(value: &str) -> bool {
    let bytes = value.as_bytes();
    let drive = bytes.len() >= 2 && bytes[0].is_ascii_alphabetic() && bytes[1] == b':';
    value.starts_with(['/', '\\']) || drive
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
    #[case::too_long(&format!("items://{{id}}/{}", "a".repeat(8192)), "a template must be at most 8192 bytes long")]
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
    #[case::exempt_by_underscore("git://{git-ref}", "git://..", &["git_ref"], Some(Ok(vec!["..".to_owned()])))]
    #[case::exempt_by_hyphen("git://{git_ref}", "git://..", &["git-ref"], Some(Ok(vec!["..".to_owned()])))]
    #[case::nul("users://{id}", "users://a%00b", &[], Some(Err(-32602)))]
    #[case::absolute("docs://{path*}", "docs:///etc/passwd", &[], Some(Err(-32602)))]
    #[case::encoded_absolute("docs://{path*}", "docs://%2Fetc/passwd", &[], Some(Err(-32602)))]
    #[case::root_relative("docs://{path*}", "docs://%5Cetc", &[], Some(Err(-32602)))]
    #[case::drive("docs://{path*}", "docs://C:/Windows", &[], Some(Err(-32602)))]
    #[case::drive_relative("users://{id}", "users://c:x", &[], Some(Err(-32602)))]
    #[case::colon_later("users://{id}", "users://ab:c", &[], Some(Ok(vec!["ab:c".to_owned()])))]
    #[case::exempt_absolute("docs://{path*}", "docs:///etc", &["path"], Some(Ok(vec!["/etc".to_owned()])))]
    #[case::newline_in_path("docs://{path*}", "docs://a\nb", &[], Some(Ok(vec!["a\nb".to_owned()])))]
    #[case::greedy_segments("x://{a}-{b}", "x://1-2-3", &[], Some(Ok(vec!["1-2".to_owned(), "3".to_owned()])))]
    #[case::special_literal("x://a.b(c)+{id}", "x://a.b(c)+7", &[], Some(Ok(vec!["7".to_owned()])))]
    #[case::literal_is_not_a_pattern("x://a.b{id}", "x://axb7", &[], None)]
    fn uris_match_templates(
        #[case] source: &str,
        #[case] uri: &str,
        #[case] exempt: &[&str],
        #[case] values: Option<Result<Vec<String>, i32>>,
    ) {
        assert_eq!(params(source, uri, exempt), values);
    }

    /// A URI made to almost match, so that a backtracking matcher tries
    /// every split of every variable: on the old matcher the paths case took
    /// 12 s at 3 KiB and grows with the cube of the length.  A regular
    /// expression reads each byte a bounded number of times, so this length
    /// finishes at once and the test needs no timer.
    #[rstest]
    #[case::segments("x://{a}-{b}-{c}.json", "-")]
    #[case::paths("x://{a*}/{b*}/{c*}/end", "a/")]
    fn a_long_uri_that_almost_matches_is_refused(#[case] source: &str, #[case] unit: &str) {
        let uri = format!("x://{}", unit.repeat(100_000));

        assert_eq!(params(source, &uri, &[]), None);
    }

    #[test]
    fn a_long_uri_that_matches_is_captured() {
        let uri = format!("x://{}.json", "-".repeat(100_000));

        let values = params("x://{a}-{b}-{c}.json", &uri, &[]).unwrap().unwrap();

        assert_eq!(
            values.iter().map(String::len).collect::<Vec<_>>(),
            [99_996, 1, 1]
        );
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

    /// The macro crate parses templates with a copy of `uri_template.rs`,
    /// because a proc-macro crate cannot share a module with this one.
    #[test]
    fn the_macro_crate_parses_templates_with_the_same_code() {
        assert!(
            include_str!("uri_template.rs")
                == include_str!("../../../fastmcp-sdk-macros/src/uri_template.rs"),
            "copy crates/fastmcp-sdk/src/resources/uri_template.rs over the macro crate's copy"
        );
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
            sample().parse::<u32>(name).map_err(|e| e.to_string()),
            parsed
        );
    }

    #[test]
    fn a_value_that_does_not_parse_is_invalid_params() {
        let error = sample().parse::<bool>("id").unwrap_err();

        assert_eq!(
            error.to_string(),
            "the value \"7\" of id is not valid: provided string was not `true` or `false` (-32602)"
        );
    }
}
