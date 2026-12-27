//! How Python reads JSON values, for the claim rules that Python `FastMCP`
//! applies with Python's truthiness, `str`, and `str.split`, so that a
//! claim of an unusual type gets the verdict it gets in Python.

use std::fmt::Write as _;

use serde_json::Value;

/// Whether Python counts a JSON value as true: not null, false, zero, or
/// empty.
pub(crate) fn truthy(value: &Value) -> bool {
    match value {
        Value::Null => false,
        Value::Bool(b) => *b,
        Value::Number(n) => n.as_f64().is_some_and(|n| n != 0.0),
        Value::String(s) => !s.is_empty(),
        Value::Array(items) => !items.is_empty(),
        Value::Object(members) => !members.is_empty(),
    }
}

/// A JSON value as Python's `str` writes it, or `None` for a list or an
/// object that is not empty, which Python writes with its `repr`, which this
/// port does not reproduce; no issuer sends a client ID like that.
pub(crate) fn text(value: &Value) -> Option<String> {
    match value {
        Value::Null => Some("None".to_owned()),
        Value::Bool(true) => Some("True".to_owned()),
        Value::Bool(false) => Some("False".to_owned()),
        Value::String(s) => Some(s.clone()),
        Value::Number(n) if n.is_f64() => Some(float(n.as_f64().unwrap_or_default())),
        Value::Number(n) => Some(n.to_string()),
        Value::Array(items) if items.is_empty() => Some("[]".to_owned()),
        Value::Object(members) if members.is_empty() => Some("{}".to_owned()),
        Value::Array(_) | Value::Object(_) => None,
    }
}

/// A number as Python compares it: a JSON number, or a boolean as 0 or 1.
pub(crate) fn number(value: &Value) -> Option<f64> {
    match value {
        Value::Number(n) => n.as_f64(),
        Value::Bool(b) => Some(f64::from(u8::from(*b))),
        _ => None,
    }
}

/// `f` as Python's `repr` writes a float: the shortest form that reads
/// back, with `.0` on a whole number below 1e16, and an exponent with a
/// sign and at least two digits outside 1e-4 to 1e16.
pub(crate) fn float(f: f64) -> String {
    let exponent = format!("{f:e}");
    let (mantissa, power) = exponent.split_once('e').unwrap_or((&exponent, "0"));
    let power: i32 = power.parse().unwrap_or_default();
    if (-4..16).contains(&power) {
        let plain = format!("{f}");
        if plain.contains('.') {
            plain
        } else {
            format!("{plain}.0")
        }
    } else {
        let sign = if power < 0 { '-' } else { '+' };
        format!("{mantissa}e{sign}{:02}", power.unsigned_abs())
    }
}

/// Splits `s` on whitespace as Python's `str.split` does, which also
/// splits on the ASCII separators U+001C to U+001F.
pub(crate) fn split(s: &str) -> Vec<String> {
    let separator = |c: char| c.is_whitespace() || ('\u{1c}'..='\u{1f}').contains(&c);
    s.split(separator)
        .filter(|part| !part.is_empty())
        .map(str::to_owned)
        .collect()
}

/// `value` as Python's `json.dumps` writes it with compact separators and
/// sorted keys: every character outside printable ASCII escaped.
pub(crate) fn json(value: &Value) -> String {
    let mut out = String::new();
    write_json(value, &mut out);
    out
}

fn write_json(value: &Value, out: &mut String) {
    match value {
        Value::String(s) => out.push_str(&json_string(s)),
        Value::Array(items) => {
            out.push('[');
            for (i, item) in items.iter().enumerate() {
                if i > 0 {
                    out.push(',');
                }
                write_json(item, out);
            }
            out.push(']');
        }
        Value::Object(members) => {
            let mut keys: Vec<_> = members.keys().collect();
            keys.sort();
            out.push('{');
            for (i, key) in keys.into_iter().enumerate() {
                if i > 0 {
                    out.push(',');
                }
                out.push_str(&json_string(key));
                out.push(':');
                write_json(&members[key], out);
            }
            out.push('}');
        }
        other => out.push_str(&other.to_string()),
    }
}

/// `text` as Python's `json.dumps` writes a string: every character
/// outside printable ASCII escaped, as `\uXXXX` or a surrogate pair.
pub(crate) fn json_string(text: &str) -> String {
    let mut out = String::with_capacity(text.len() + 2);
    out.push('"');
    for c in text.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            '\u{8}' => out.push_str("\\b"),
            '\u{c}' => out.push_str("\\f"),
            ' '..='~' => out.push(c),
            _ => {
                let mut units = [0; 2];
                for unit in c.encode_utf16(&mut units) {
                    let _ = write!(out, "\\u{unit:04x}");
                }
            }
        }
    }
    out.push('"');
    out
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::{Value, json};

    #[rstest]
    #[case::null(json!(null), Some("None"))]
    #[case::true_(json!(true), Some("True"))]
    #[case::false_(json!(false), Some("False"))]
    #[case::text(json!("text"), Some("text"))]
    #[case::integer(json!(42), Some("42"))]
    #[case::negative(json!(-7), Some("-7"))]
    #[case::fraction(json!(1.5), Some("1.5"))]
    #[case::whole_float(json!(3.0), Some("3.0"))]
    #[case::large_float(json!(1e20), Some("1e+20"))]
    #[case::tiny_float(json!(1.5e-7), Some("1.5e-07"))]
    #[case::small_float(json!(0.0001), Some("0.0001"))]
    #[case::empty_list(json!([]), Some("[]"))]
    #[case::empty_object(json!({}), Some("{}"))]
    #[case::list(json!(["a"]), None)]
    #[case::object(json!({"a": 1}), None)]
    fn text_follows_python_str(#[case] value: Value, #[case] expected: Option<&str>) {
        assert_eq!(super::text(&value).as_deref(), expected);
    }

    #[rstest]
    #[case::null(json!(null), false)]
    #[case::zero(json!(0.0), false)]
    #[case::number(json!(2), true)]
    #[case::empty_string(json!(""), false)]
    #[case::string(json!("false"), true)]
    #[case::empty_list(json!([]), false)]
    #[case::list(json!([null]), true)]
    #[case::empty_object(json!({}), false)]
    #[case::object(json!({"a": null}), true)]
    fn truthy_follows_python(#[case] value: Value, #[case] expected: bool) {
        assert_eq!(super::truthy(&value), expected);
    }

    #[test]
    fn json_sorts_keys_and_escapes_like_python() {
        let value = json!({"b": ["t\u{e9}", null, 1], "a": {"\u{1f600}": true}});
        let expected = r#"{"a":{"\ud83d\ude00":true},"b":["t\u00e9",null,1]}"#;
        assert_eq!(super::json(&value), expected);
    }

    #[test]
    fn json_string_escapes_controls_like_python() {
        let expected = r#""q\"b\\n\nr\rt\tb\bf\f\u0001""#;
        assert_eq!(
            super::json_string("q\"b\\n\nr\rt\tb\u{8}f\u{c}\u{1}"),
            expected
        );
    }

    #[test]
    fn split_follows_python() {
        assert_eq!(
            super::split(" a\tb\u{2003}c\u{1f}d\u{85}e  "),
            ["a", "b", "c", "d", "e"]
        );
    }
}
