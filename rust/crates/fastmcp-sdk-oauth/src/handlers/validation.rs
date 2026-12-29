//! Request validation with pydantic's words.  The MCP SDK validates every
//! request with a pydantic model and sends `stringify_pydantic_error` of
//! the failure as the `error_description`: one `location: message` line
//! for each error, in the order of the model's fields.  Clients show the
//! description to people, and tests compare it, so these are pydantic's
//! messages.

use std::fmt::Write as _;

use super::form::{Form, Value};
use crate::redirect;

pub(crate) const REQUIRED: &str = "Field required";
pub(crate) const STRING: &str = "Input should be a valid string";

/// The errors of one validation, in order.
#[derive(Debug, Default)]
pub(crate) struct Errors {
    prefix: String,
    lines: Vec<String>,
}

impl Errors {
    /// Errors whose locations start with `prefix`, as a tagged union's
    /// do.
    pub(crate) fn tagged(prefix: &str) -> Self {
        Self {
            prefix: format!("{prefix}."),
            lines: Vec::new(),
        }
    }

    pub(crate) fn add(&mut self, loc: &str, message: &str) {
        self.lines.push(format!("{}{loc}: {message}", self.prefix));
    }

    pub(crate) fn is_empty(&self) -> bool {
        self.lines.is_empty()
    }

    /// `stringify_pydantic_error`, or `None` when there were no errors.
    pub(crate) fn describe(&self) -> Option<String> {
        (!self.is_empty()).then(|| self.lines.join("\n"))
    }

    /// A required text field.
    pub(crate) fn required(&mut self, form: &Form, key: &str) -> Option<String> {
        match form.get(key) {
            Some(Value::Text(text)) => Some(text.clone()),
            Some(Value::File) => {
                self.add(key, STRING);
                None
            }
            None => {
                self.add(key, REQUIRED);
                None
            }
        }
    }

    /// An optional text field: `None` when absent.
    pub(crate) fn optional(&mut self, form: &Form, key: &str) -> Option<String> {
        match form.get(key) {
            Some(Value::Text(text)) => Some(text.clone()),
            Some(Value::File) => {
                self.add(key, STRING);
                None
            }
            None => None,
        }
    }

    /// An optional field that must be one of `allowed`.
    pub(crate) fn literal(&mut self, form: &Form, key: &str, allowed: &[&str]) -> Option<String> {
        let value = form.get(key)?;
        match value {
            Value::Text(text) if allowed.contains(&text.as_str()) => Some(text.clone()),
            _ => {
                self.add(key, &literal_message(allowed));
                None
            }
        }
    }

    /// An optional `AnyUrl` field, normalized as pydantic writes it.
    pub(crate) fn url(&mut self, form: &Form, key: &str) -> Option<String> {
        match form.get(key)? {
            Value::Text(text) => match redirect::normalize_url(text) {
                Ok(url) => Some(url),
                Err(message) => {
                    self.add(key, &message);
                    None
                }
            },
            Value::File => {
                self.add(key, "URL input should be a string or URL");
                None
            }
        }
    }
}

/// pydantic's message for a value outside a `Literal`.
pub(crate) fn literal_message(allowed: &[&str]) -> String {
    let quoted: Vec<String> = allowed.iter().map(|a| format!("'{a}'")).collect();
    match quoted.split_last() {
        Some((last, [])) => format!("Input should be {last}"),
        Some((last, rest)) => format!("Input should be {} or {last}", rest.join(", ")),
        None => "Input should be".to_owned(),
    }
}

/// Python's `repr` of a list of strings, which the SDK puts in its
/// unsupported grant type message.
pub(crate) fn python_list(items: &[String]) -> String {
    let items: Vec<String> = items.iter().map(|item| python_str(item)).collect();
    format!("[{}]", items.join(", "))
}

/// Python's `repr` of a string: single quotes, unless the string has a
/// single quote and no double quote.
fn python_str(text: &str) -> String {
    let quote = if text.contains('\'') && !text.contains('"') {
        '"'
    } else {
        '\''
    };
    let mut out = String::from(quote);
    for c in text.chars() {
        match c {
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            c if c == quote => {
                out.push('\\');
                out.push(c);
            }
            c if c.is_control() => {
                let _ = write!(out, "\\x{:02x}", u32::from(c));
            }
            c => out.push(c),
        }
    }
    out.push(quote);
    out
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::{literal_message, python_list};

    #[rstest]
    #[case::one(&["code"], "Input should be 'code'")]
    #[case::two(&["web", "native"], "Input should be 'web' or 'native'")]
    #[case::three(&["a", "b", "c"], "Input should be 'a', 'b' or 'c'")]
    #[case::none(&[], "Input should be")]
    fn literal_messages_read_like_pydantic(#[case] allowed: &[&str], #[case] expected: &str) {
        assert_eq!(literal_message(allowed), expected);
    }

    #[rstest]
    #[case::plain(&["authorization_code", "refresh_token"], "['authorization_code', 'refresh_token']")]
    #[case::single_quote(&["it's"], "[\"it's\"]")]
    #[case::both_quotes(&["'\""], "['\\'\"']")]
    #[case::escapes(&["a\\b\n\r\t\u{1}"], "['a\\\\b\\n\\r\\t\\x01']")]
    #[case::empty(&[], "[]")]
    fn lists_read_like_python_repr(#[case] items: &[&str], #[case] expected: &str) {
        let items: Vec<String> = items.iter().map(|s| (*s).to_owned()).collect();
        assert_eq!(python_list(&items), expected);
    }
}
