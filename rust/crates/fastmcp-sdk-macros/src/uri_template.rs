//! The syntax of a URI template: literal text, `{name}` variables, and
//! `{name*}` variables.
//!
//! The `#[resource]` macro parses templates at compile time and the runtime
//! parses those given to `Resource::new`.  A proc-macro crate cannot share
//! a module with the library it serves, so
//! `crates/fastmcp-sdk-macros/src/uri_template.rs` is a byte-for-byte copy of
//! this file, and a test in the library fails when the two differ.

/// The longest template, in bytes, that is accepted.  The limit keeps the
/// pattern a template compiles to well within the size the regex engine
/// accepts.
const MAX_LEN: usize = 8192;

const TOO_LONG: &str = "a template must be at most 8192 bytes long";
const UNOPENED: &str = "a `}` has no matching `{`";
const UNCLOSED: &str = "a `{` has no matching `}`";
const UNSUPPORTED: &str = "a variable must be {name} or {name*}, with a name of letters, \
     digits, `_`, and `-`; query expressions such as {?a,b} are not supported";
const REPEATED: &str = "a variable appears more than once";

/// One piece of a parsed URI template.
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

/// The parts of `source`, or `None` when it has no `{` and so is a fixed
/// URI.  The error is the reason the template is not valid.
pub(crate) fn parse(source: &str) -> Result<Option<Vec<Part>>, &'static str> {
    if !source.contains('{') {
        return Ok(None);
    }
    if source.len() > MAX_LEN {
        return Err(TOO_LONG);
    }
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
    let mut names = variables(&parts);
    names.sort_unstable();
    let count = names.len();
    names.dedup();
    if names.len() < count {
        return Err(REPEATED);
    }
    Ok(Some(parts))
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

/// The names of the template's variables, in order.
pub(crate) fn variables(parts: &[Part]) -> Vec<&str> {
    let names = parts.iter().filter_map(|part| match part {
        Part::Variable { name, .. } => Some(name.as_str()),
        Part::Literal(_) => None,
    });
    names.collect()
}
