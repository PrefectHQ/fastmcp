//! JSON text in the forms Python writes it, so that the tools these
//! transforms serve answer with the bytes Python `FastMCP`'s tools answer
//! with.
//!
//! `serde_json` sorts the keys of a map and writes no spaces after its
//! separators.  Python's `json.dumps` keeps the order a dict was built in,
//! writes `", "` and `": "`, or a newline and two spaces per level with
//! `indent=2`, and escapes every character outside printable ASCII.
//! Pydantic's `to_json` keeps the order too, but writes no spaces and
//! leaves non-ASCII characters as they are.

use std::fmt::Write as _;

use serde_json::Value;

/// A JSON value whose objects keep the order their fields were given in.
#[derive(Clone, Debug, PartialEq)]
pub(crate) enum Ordered {
    Object(Vec<(String, Ordered)>),
    Array(Vec<Ordered>),
    /// A value written as it is, its objects with their keys sorted.
    Value(Value),
}

impl From<Value> for Ordered {
    fn from(value: Value) -> Self {
        Self::Value(value)
    }
}

impl Ordered {
    /// An object of `fields`, in that order.
    pub(crate) fn object<'a>(fields: impl IntoIterator<Item = (&'a str, Ordered)>) -> Self {
        let fields = fields
            .into_iter()
            .map(|(key, value)| (key.to_owned(), value));
        Self::Object(fields.collect())
    }
}

/// How a value is written.
#[derive(Clone, Copy, Debug)]
pub(crate) enum Style {
    /// Python's `json.dumps(value)`.
    Dumps,
    /// Python's `json.dumps(value, indent=2)`.
    Indented,
    /// Pydantic's `to_json(value)`.
    Pydantic,
}

/// `value` written in `style`.
pub(crate) fn write(value: &Ordered, style: Style) -> String {
    let mut out = String::new();
    Writer {
        style,
        out: &mut out,
    }
    .ordered(value, 0);
    out
}

struct Writer<'a> {
    style: Style,
    out: &'a mut String,
}

impl Writer<'_> {
    fn ordered(&mut self, value: &Ordered, depth: usize) {
        match value {
            Ordered::Object(fields) => {
                let fields = fields
                    .iter()
                    .map(|(key, value)| (key.as_str(), Item::Ordered(value)));
                self.object(fields, depth);
            }
            Ordered::Array(items) => self.array(items.iter().map(Item::Ordered), depth),
            Ordered::Value(value) => self.value(value, depth),
        }
    }

    fn value(&mut self, value: &Value, depth: usize) {
        match value {
            Value::Object(map) => {
                let fields = map
                    .iter()
                    .map(|(key, value)| (key.as_str(), Item::Value(value)));
                self.object(fields, depth);
            }
            Value::Array(items) => self.array(items.iter().map(Item::Value), depth),
            Value::String(text) => self.string(text),
            other => self.out.push_str(&other.to_string()),
        }
    }

    fn item(&mut self, item: Item<'_>, depth: usize) {
        match item {
            Item::Ordered(value) => self.ordered(value, depth),
            Item::Value(value) => self.value(value, depth),
        }
    }

    fn object<'v>(
        &mut self,
        fields: impl ExactSizeIterator<Item = (&'v str, Item<'v>)>,
        depth: usize,
    ) {
        if fields.len() == 0 {
            self.out.push_str("{}");
            return;
        }
        self.out.push('{');
        for (index, (key, value)) in fields.enumerate() {
            self.separate(index, depth + 1);
            self.string(key);
            self.out.push_str(match self.style {
                Style::Pydantic => ":",
                Style::Dumps | Style::Indented => ": ",
            });
            self.item(value, depth + 1);
        }
        self.close(depth, '}');
    }

    fn array<'v>(&mut self, items: impl ExactSizeIterator<Item = Item<'v>>, depth: usize) {
        if items.len() == 0 {
            self.out.push_str("[]");
            return;
        }
        self.out.push('[');
        for (index, item) in items.enumerate() {
            self.separate(index, depth + 1);
            self.item(item, depth + 1);
        }
        self.close(depth, ']');
    }

    /// What comes before the item at `index` of a container whose items
    /// sit at `depth`.
    fn separate(&mut self, index: usize, depth: usize) {
        match (self.style, index) {
            (Style::Indented, 0) => self.indent(depth),
            (Style::Indented, _) => {
                self.out.push(',');
                self.indent(depth);
            }
            (Style::Dumps, 1..) => self.out.push_str(", "),
            (Style::Pydantic, 1..) => self.out.push(','),
            (Style::Dumps | Style::Pydantic, 0) => {}
        }
    }

    fn close(&mut self, depth: usize, bracket: char) {
        if matches!(self.style, Style::Indented) {
            self.indent(depth);
        }
        self.out.push(bracket);
    }

    fn indent(&mut self, depth: usize) {
        self.out.push('\n');
        self.out.push_str(&"  ".repeat(depth));
    }

    fn string(&mut self, text: &str) {
        let ascii = !matches!(self.style, Style::Pydantic);
        self.out.push('"');
        for c in text.chars() {
            match c {
                '"' => self.out.push_str("\\\""),
                '\\' => self.out.push_str("\\\\"),
                '\n' => self.out.push_str("\\n"),
                '\r' => self.out.push_str("\\r"),
                '\t' => self.out.push_str("\\t"),
                '\u{8}' => self.out.push_str("\\b"),
                '\u{c}' => self.out.push_str("\\f"),
                ' '..='~' => self.out.push(c),
                c if c < ' ' || (ascii && !c.is_ascii()) || (ascii && c == '\u{7f}') => {
                    let mut units = [0; 2];
                    for unit in c.encode_utf16(&mut units) {
                        let _ = write!(self.out, "\\u{unit:04x}");
                    }
                }
                c => self.out.push(c),
            }
        }
        self.out.push('"');
    }
}

/// An item of a container, of either kind.
#[derive(Clone, Copy)]
enum Item<'a> {
    Ordered(&'a Ordered),
    Value(&'a Value),
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::json;

    use super::{Ordered, Style, write};

    fn sample() -> Ordered {
        Ordered::object([
            ("name", json!("é \"x\"\n").into()),
            (
                "list",
                Ordered::Array(vec![json!(1).into(), json!(null).into()]),
            ),
            ("empty", Ordered::Array(Vec::new())),
            ("sorted", json!({ "b": [true], "a": {} }).into()),
        ])
    }

    #[rstest]
    #[case::dumps(
        Style::Dumps,
        r#"{"name": "\u00e9 \"x\"\n", "list": [1, null], "empty": [], "sorted": {"a": {}, "b": [true]}}"#
    )]
    #[case::indented(
        Style::Indented,
        "{\n  \"name\": \"\\u00e9 \\\"x\\\"\\n\",\n  \"list\": [\n    1,\n    null\n  ],\n  \"empty\": [],\n  \"sorted\": {\n    \"a\": {},\n    \"b\": [\n      true\n    ]\n  }\n}"
    )]
    #[case::pydantic(
        Style::Pydantic,
        r#"{"name":"é \"x\"\n","list":[1,null],"empty":[],"sorted":{"a":{},"b":[true]}}"#
    )]
    fn values_are_written_as_python_writes_them(#[case] style: Style, #[case] expected: &str) {
        assert_eq!(write(&sample(), style), expected);
    }

    #[rstest]
    #[case::control(
        "\u{1}\r\t\u{8}\u{c}\\",
        r#""\u0001\r\t\b\f\\""#,
        r#""\u0001\r\t\b\f\\""#
    )]
    #[case::delete("\u{7f}", r#""\u007f""#, "\"\u{7f}\"")]
    #[case::astral("😀", r#""\ud83d\ude00""#, "\"😀\"")]
    fn strings_escape_as_python_escapes_them(
        #[case] text: &str,
        #[case] dumps: &str,
        #[case] pydantic: &str,
    ) {
        let value = Ordered::Value(json!(text));
        assert_eq!(
            (write(&value, Style::Dumps), write(&value, Style::Pydantic)),
            (dumps.to_owned(), pydantic.to_owned())
        );
    }

    #[test]
    fn an_empty_object_is_two_braces() {
        assert_eq!(write(&Ordered::Object(Vec::new()), Style::Indented), "{}");
    }
}
