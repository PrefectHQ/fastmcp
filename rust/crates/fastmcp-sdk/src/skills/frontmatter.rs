//! Reading and checking the YAML frontmatter of a `SKILL.md`, with the
//! Python port's rules, so that a skill one port accepts the others accept too.

use std::fmt;

use serde::de::{self, Deserialize, Deserializer, MapAccess, SeqAccess, Visitor};
use serde_json::{Map, Number, Value};

use super::SkillError;
use crate::protocol::JsonObject;

const NAME_RULE: &str = "name must be 1-64 lowercase letters, digits, or hyphens; \
     it cannot start or end with a hyphen or contain consecutive hyphens";
const NOT_JSON: &str = "frontmatter must contain only finite JSON values";

/// The frontmatter of a `SKILL.md`: UTF-8 with an optional byte-order mark,
/// LF or CRLF line endings, between `---` lines at the start of the file.
pub(crate) fn parse(content: &[u8]) -> Result<JsonObject, SkillError> {
    let content = content.strip_prefix(b"\xef\xbb\xbf").unwrap_or(content);
    let text = std::str::from_utf8(content).map_err(not_utf8)?;
    let yaml =
        block(text).ok_or_else(|| SkillError::new("SKILL.md must begin with YAML frontmatter"))?;
    let value = yaml_serde::from_str::<Json>(yaml).map_err(|error| not_yaml(&error))?;
    let Value::Object(frontmatter) = value.0 else {
        return Err(SkillError::new("frontmatter must be a mapping"));
    };
    validate(&frontmatter)?;
    Ok(frontmatter)
}

fn not_utf8(_: std::str::Utf8Error) -> SkillError {
    SkillError::new("SKILL.md is not valid UTF-8")
}

fn not_yaml(error: &yaml_serde::Error) -> SkillError {
    SkillError::new(format!("frontmatter is not valid YAML: {error}"))
}

/// The text between the opening `---` line and the first closing `---`
/// line, as Python's `\A---\r?\n(.*?)\r?\n---(?:\r?\n|\Z)` finds it.
fn block(text: &str) -> Option<&str> {
    let rest = text
        .strip_prefix("---\n")
        .or_else(|| text.strip_prefix("---\r\n"))?;
    rest.match_indices('\n').find_map(|(index, _)| {
        let after = rest[index + 1..].strip_prefix("---")?;
        let closed = after.is_empty() || after.starts_with('\n') || after.starts_with("\r\n");
        let body = &rest[..index];
        closed.then(|| body.strip_suffix('\r').unwrap_or(body))
    })
}

/// Applies the Agent Skills field rules of the Python port's
/// `SkillFrontmatter`.
pub(crate) fn validate(frontmatter: &JsonObject) -> Result<(), SkillError> {
    let name = frontmatter.get("name").and_then(Value::as_str);
    if !name.is_some_and(valid_name) {
        return Err(SkillError::new(NAME_RULE));
    }
    let description = frontmatter.get("description").and_then(Value::as_str);
    if !description
        .is_some_and(|d| !d.trim_matches(is_python_space).is_empty() && d.chars().count() <= 1024)
    {
        return Err(SkillError::new(
            "description must contain 1-1024 characters",
        ));
    }
    let rules: [Rule; 5] = [
        ("license", Value::is_string, "license must be a string"),
        (
            "allowed-tools",
            is_tools,
            "allowed-tools must be a string or a list of strings",
        ),
        (
            "compatibility",
            Value::is_string,
            "compatibility must be a string",
        ),
        (
            "compatibility",
            is_compatibility,
            "compatibility must contain 1-500 characters",
        ),
        ("metadata", Value::is_object, "metadata must be a mapping"),
    ];
    match rules
        .into_iter()
        .find(|(key, check, _)| frontmatter.get(*key).is_some_and(|value| !check(value)))
    {
        Some((_, _, message)) => Err(SkillError::new(message)),
        None => Ok(()),
    }
}

/// A frontmatter key, the check its value must pass when present, and
/// the message when it fails.
type Rule = (&'static str, fn(&Value) -> bool, &'static str);

/// Python's `^(?!-)(?!.*--)[a-z0-9-]+(?<!-)$`, at most 64 characters.
pub(crate) fn valid_name(name: &str) -> bool {
    (1..=64).contains(&name.len())
        && name
            .bytes()
            .all(|b| matches!(b, b'a'..=b'z' | b'0'..=b'9' | b'-'))
        && !name.starts_with('-')
        && !name.ends_with('-')
        && !name.contains("--")
}

fn is_tools(value: &Value) -> bool {
    match value {
        Value::String(_) => true,
        Value::Array(items) => items.iter().all(Value::is_string),
        _ => false,
    }
}

/// Whether a compatibility string has 1 to 500 characters.  A value that
/// is not a string fails the rule before this one.
fn is_compatibility(value: &Value) -> bool {
    value
        .as_str()
        .is_none_or(|text| (1..=500).contains(&text.chars().count()))
}

/// Python's `str.isspace`, which also counts the separators U+001C to
/// U+001F.
fn is_python_space(c: char) -> bool {
    c.is_whitespace() || ('\x1c'..='\x1f').contains(&c)
}

/// A YAML value read as JSON.  Unlike `serde_json::Value`, it rejects
/// duplicate keys and infinite or NaN numbers, as the Python port does.
struct Json(Value);

impl<'de> Deserialize<'de> for Json {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        deserializer.deserialize_any(JsonVisitor)
    }
}

struct JsonVisitor;

impl<'de> Visitor<'de> for JsonVisitor {
    type Value = Json;

    fn expecting(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("a JSON value")
    }

    fn visit_unit<E>(self) -> Result<Json, E> {
        Ok(Json(Value::Null))
    }

    fn visit_bool<E>(self, value: bool) -> Result<Json, E> {
        Ok(Json(Value::Bool(value)))
    }

    fn visit_i64<E>(self, value: i64) -> Result<Json, E> {
        Ok(Json(Value::from(value)))
    }

    fn visit_u64<E>(self, value: u64) -> Result<Json, E> {
        Ok(Json(Value::from(value)))
    }

    fn visit_f64<E: de::Error>(self, value: f64) -> Result<Json, E> {
        let number = Number::from_f64(value).ok_or_else(|| E::custom(NOT_JSON))?;
        Ok(Json(Value::Number(number)))
    }

    fn visit_str<E>(self, value: &str) -> Result<Json, E> {
        Ok(Json(Value::String(value.to_owned())))
    }

    fn visit_seq<A: SeqAccess<'de>>(self, mut seq: A) -> Result<Json, A::Error> {
        let mut items = Vec::new();
        while let Some(Json(item)) = seq.next_element()? {
            items.push(item);
        }
        Ok(Json(Value::Array(items)))
    }

    fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Json, A::Error> {
        let mut object = Map::new();
        while let Some(key) = map.next_key::<Key>()? {
            let Json(value) = map.next_value()?;
            if object.insert(key.0.clone(), value).is_some() {
                return Err(de::Error::custom(format!(
                    "duplicate frontmatter key: {}",
                    key.0
                )));
            }
        }
        Ok(Json(Value::Object(object)))
    }
}

/// A mapping key, which must be a string.
struct Key(String);

impl<'de> Deserialize<'de> for Key {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        Json::deserialize(deserializer)?
            .0
            .as_str()
            .map(|key| Key(key.to_owned()))
            .ok_or_else(|| de::Error::custom("frontmatter mapping keys must be strings"))
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::{Value, json};

    use super::{block, parse};

    #[rstest]
    #[case::lf("---\na: 1\n---\nbody", Some("a: 1"))]
    #[case::crlf("---\r\na: 1\r\n---\r\nbody", Some("a: 1"))]
    #[case::at_the_end("---\na: 1\n---", Some("a: 1"))]
    #[case::first_close("---\na: 1\n---\nb\n---\n", Some("a: 1"))]
    #[case::dashes_inside("---\na: 1\n----\n---\n", Some("a: 1\n----"))]
    #[case::no_opening("a: 1\n---\n", None)]
    #[case::no_closing("---\na: 1\n", None)]
    #[case::empty("---\n---\n", None)]
    fn block_finds_the_frontmatter(#[case] text: &str, #[case] expected: Option<&str>) {
        assert_eq!(block(text), expected);
    }

    fn skill_md(frontmatter: &str) -> Vec<u8> {
        format!("---\n{frontmatter}\n---\nBody\n").into_bytes()
    }

    #[rstest]
    #[case::minimal(skill_md("name: a\ndescription: d"), json!({ "name": "a", "description": "d" }))]
    #[case::bom(b"\xef\xbb\xbf---\nname: a\ndescription: d\n---\n".to_vec(), json!({ "name": "a", "description": "d" }))]
    #[case::every_field(
        skill_md("name: a-1\ndescription: d\nlicense: MIT\nallowed-tools: [x, y]\ncompatibility: any\nmetadata: { n: 1, f: 1.5, b: true, z: null, neg: -2 }"),
        json!({
            "name": "a-1", "description": "d", "license": "MIT", "allowed-tools": ["x", "y"],
            "compatibility": "any", "metadata": { "n": 1, "f": 1.5, "b": true, "z": null, "neg": -2 },
        })
    )]
    #[case::tools_as_text(skill_md("name: a\ndescription: d\nallowed-tools: x y"), json!({ "name": "a", "description": "d", "allowed-tools": "x y" }))]
    fn valid_frontmatter_is_read(#[case] content: Vec<u8>, #[case] expected: Value) {
        assert_eq!(parse(&content).map(Value::Object), Ok(expected));
    }

    const NAME_RULE: &str = "name must be 1-64 lowercase letters, digits, or hyphens; it cannot start or end with a hyphen or contain consecutive hyphens";

    #[rstest]
    #[case::not_utf8(b"---\n\xff\n---\n".to_vec(), "SKILL.md is not valid UTF-8")]
    #[case::no_frontmatter(b"# Title\n".to_vec(), "SKILL.md must begin with YAML frontmatter")]
    #[case::not_yaml(
        skill_md("a: [1"),
        "frontmatter is not valid YAML: did not find expected ',' or ']' at line 2 column 1, while parsing a flow sequence at line 1 column 4"
    )]
    #[case::not_a_mapping(skill_md("- a"), "frontmatter must be a mapping")]
    #[case::duplicate_key(
        skill_md("name: a\nname: b"),
        "frontmatter is not valid YAML: duplicate frontmatter key: name"
    )]
    #[case::key_not_a_string(
        skill_md("1: a"),
        "frontmatter is not valid YAML: frontmatter mapping keys must be strings"
    )]
    #[case::infinite(
        skill_md("name: a\ndescription: d\nx: .inf"),
        "frontmatter is not valid YAML: x: frontmatter must contain only finite JSON values at line 3 column 4"
    )]
    #[case::integer_too_big(
        skill_md("name: a\ndescription: d\nx: 99999999999999999999999"),
        "frontmatter is not valid YAML: x: invalid type: integer `99999999999999999999999` as u128, expected a JSON value at line 3 column 4"
    )]
    #[case::name_missing(skill_md("description: d"), NAME_RULE)]
    #[case::name_uppercase(skill_md("name: Abc\ndescription: d"), NAME_RULE)]
    #[case::name_leading_hyphen(skill_md("name: -a\ndescription: d"), NAME_RULE)]
    #[case::name_trailing_hyphen(skill_md("name: a-\ndescription: d"), NAME_RULE)]
    #[case::name_double_hyphen(skill_md("name: a--b\ndescription: d"), NAME_RULE)]
    #[case::name_too_long(skill_md(&format!("name: {}\ndescription: d", "a".repeat(65))), NAME_RULE)]
    #[case::description_missing(skill_md("name: a"), "description must contain 1-1024 characters")]
    #[case::description_blank(
        skill_md("name: a\ndescription: ' '"),
        "description must contain 1-1024 characters"
    )]
    #[case::description_too_long(skill_md(&format!("name: a\ndescription: {}", "é".repeat(1025))), "description must contain 1-1024 characters")]
    #[case::license(
        skill_md("name: a\ndescription: d\nlicense: 1"),
        "license must be a string"
    )]
    #[case::tools_not_strings(
        skill_md("name: a\ndescription: d\nallowed-tools: [1]"),
        "allowed-tools must be a string or a list of strings"
    )]
    #[case::tools_a_mapping(
        skill_md("name: a\ndescription: d\nallowed-tools: {}"),
        "allowed-tools must be a string or a list of strings"
    )]
    #[case::description_separators(
        skill_md("name: a\ndescription: \"\\x1c\""),
        "description must contain 1-1024 characters"
    )]
    #[case::compatibility_not_a_string(
        skill_md("name: a\ndescription: d\ncompatibility: 1"),
        "compatibility must be a string"
    )]
    #[case::compatibility_empty(
        skill_md("name: a\ndescription: d\ncompatibility: ''"),
        "compatibility must contain 1-500 characters"
    )]
    #[case::metadata(
        skill_md("name: a\ndescription: d\nmetadata: [1]"),
        "metadata must be a mapping"
    )]
    fn invalid_frontmatter_is_rejected(#[case] content: Vec<u8>, #[case] message: &str) {
        assert_eq!(parse(&content).unwrap_err().to_string(), message);
    }

    /// Python reads frontmatter with `PyYAML`, as YAML 1.1, where a plain `yes` is a
    /// boolean, so the Python port rejects `name: yes`.  `yaml_serde`
    /// follows YAML 1.2 and reads the string "yes", so this port accepts it.
    /// Matching Python needs a YAML parser that reports whether a scalar was
    /// quoted.
    #[test]
    fn a_plain_yes_name_is_accepted_though_python_rejects_it() {
        let frontmatter = parse(&skill_md("name: yes\ndescription: d"));

        assert_eq!(
            frontmatter.map(Value::Object),
            Ok(json!({ "name": "yes", "description": "d" }))
        );
    }

    #[test]
    fn a_long_description_of_1024_characters_is_accepted() {
        let content = skill_md(&format!("name: a\ndescription: {}", "é".repeat(1024)));

        assert!(parse(&content).is_ok());
    }
}
