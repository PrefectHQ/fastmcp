//! Reading a tool's arguments from a request, and saying what is wrong with
//! arguments that do not fit.

use schemars::JsonSchema;
use serde::de::DeserializeOwned;
use serde_json::Value;

use crate::{protocol::JsonObject, tools::ToolError};

/// A type that a tool can take as an argument: one that serde can
/// deserialize and schemars can describe.
#[diagnostic::on_unimplemented(
    message = "`{Self}` cannot be a tool argument",
    note = "derive serde::Deserialize and schemars::JsonSchema (schemars 1.x) for it"
)]
pub trait ToolArgument: DeserializeOwned + JsonSchema {}

impl<T: DeserializeOwned + JsonSchema> ToolArgument for T {}

/// The request's arguments as `A`.  A mismatch is a tool error that names
/// the argument and what it must be, read from the input `schema`, so the
/// model sees what was wrong and can retry.
pub(crate) fn parse<A: DeserializeOwned>(
    arguments: &Value,
    schema: &JsonObject,
) -> Result<A, ToolError> {
    match unknown(arguments, schema) {
        Some(name) => Err(ToolError::new(format!(
            "invalid arguments: {} is not in the schema",
            quoted(name)
        ))),
        None => A::deserialize(arguments).map_err(|error| invalid(&error, arguments, schema)),
    }
}

/// What is wrong with `arguments` for the input `schema`, in the words of
/// the error a call with them gets, or `None` when the schema check finds
/// nothing.  serde can still refuse arguments that pass it.
pub(crate) fn mismatch(arguments: &Value, schema: &JsonObject) -> Option<String> {
    match unknown(arguments, schema) {
        Some(name) => Some(format!("{} is not in the schema", quoted(name))),
        None => problem("", arguments, schema),
    }
}

/// The first argument that a closed input `schema`, one with
/// `additionalProperties: false`, does not name.
fn unknown<'a>(arguments: &'a Value, schema: &JsonObject) -> Option<&'a str> {
    if schema.get("additionalProperties") != Some(&Value::Bool(false)) {
        return None;
    }
    let properties = schema.get("properties").and_then(Value::as_object);
    let named = |name: &&String| properties.is_some_and(|p| p.contains_key(name.as_str()));
    let name = arguments.as_object()?.keys().find(|name| !named(name))?;
    Some(name)
}

/// The error for arguments that serde refused.  The schema check finds the
/// argument at fault in the common cases; serde's own message, which does
/// not name the argument, is the fallback.
fn invalid(error: &serde_json::Error, arguments: &Value, schema: &JsonObject) -> ToolError {
    let reason = problem("", arguments, schema).unwrap_or_else(|| error.to_string());
    ToolError::new(format!("invalid arguments: {reason}"))
}

/// The first way `value`, at `path`, does not fit `schema`: a wrong JSON
/// type, a value outside an enum or a numeric bound, or a missing required
/// property, looked for in nested objects and arrays too.
fn problem(path: &str, value: &Value, schema: &JsonObject) -> Option<String> {
    let found = wrong_type(path, value, schema)
        .or_else(|| not_a_choice(path, value, schema))
        .or_else(|| out_of_bounds(path, value, schema));
    if found.is_some() {
        return found;
    }
    match value {
        Value::Object(object) => object_problem(path, object, schema),
        Value::Array(items) => {
            let items_schema = schema.get("items").and_then(Value::as_object)?;
            let path = format!("{path}[]");
            items
                .iter()
                .find_map(|item| problem(&path, item, items_schema))
        }
        _ => None,
    }
}

fn object_problem(path: &str, object: &JsonObject, schema: &JsonObject) -> Option<String> {
    let required = schema.get("required").and_then(Value::as_array);
    let missing = required
        .into_iter()
        .flatten()
        .filter_map(Value::as_str)
        .find(|name| !object.contains_key(*name));
    if let Some(name) = missing {
        return Some(format!("{} is required", quoted(&join(path, name))));
    }
    let properties = schema.get("properties").and_then(Value::as_object)?;
    object.iter().find_map(|(name, value)| {
        let property = properties.get(name).and_then(Value::as_object)?;
        problem(&join(path, name), value, property)
    })
}

fn join(path: &str, name: &str) -> String {
    if path.is_empty() {
        name.to_owned()
    } else {
        format!("{path}.{name}")
    }
}

fn quoted(path: &str) -> String {
    format!("{path:?}")
}

fn wrong_type(path: &str, value: &Value, schema: &JsonObject) -> Option<String> {
    let expected: Vec<&str> = match schema.get("type")? {
        Value::String(name) => vec![name.as_str()],
        Value::Array(names) => names.iter().filter_map(Value::as_str).collect(),
        _ => return None,
    };
    if expected.iter().any(|name| has_type(value, name)) {
        return None;
    }
    let expected: Vec<&str> = expected.into_iter().map(described).collect();
    Some(format!(
        "{} must be {}, not {}",
        quoted(path),
        expected.join(" or "),
        found(value)
    ))
}

fn has_type(value: &Value, name: &str) -> bool {
    match (name, value) {
        ("integer", Value::Number(number)) => number.is_i64() || number.is_u64(),
        ("number", Value::Number(_))
        | ("string", Value::String(_))
        | ("boolean", Value::Bool(_))
        | ("object", Value::Object(_))
        | ("array", Value::Array(_))
        | ("null", Value::Null) => true,
        _ => false,
    }
}

fn described(name: &str) -> &str {
    match name {
        "integer" => "an integer",
        "number" => "a number",
        "string" => "a string",
        "boolean" => "true or false",
        "object" => "an object",
        "array" => "an array",
        other => other,
    }
}

fn found(value: &Value) -> String {
    match value {
        Value::String(_) => "a string".to_owned(),
        Value::Object(_) => "an object".to_owned(),
        Value::Array(_) => "an array".to_owned(),
        other => other.to_string(),
    }
}

fn not_a_choice(path: &str, value: &Value, schema: &JsonObject) -> Option<String> {
    let choices = schema.get("enum").and_then(Value::as_array)?;
    if choices.contains(value) {
        return None;
    }
    let choices: Vec<String> = choices.iter().map(Value::to_string).collect();
    Some(format!(
        "{} must be one of {}",
        quoted(path),
        choices.join(", ")
    ))
}

fn out_of_bounds(path: &str, value: &Value, schema: &JsonObject) -> Option<String> {
    let number = value.as_f64()?;
    let bound = |key: &str| schema.get(key).and_then(Value::as_f64);
    if let Some(minimum) = bound("minimum").filter(|minimum| number < *minimum) {
        return Some(format!("{} must be at least {minimum}", quoted(path)));
    }
    let maximum = bound("maximum").filter(|maximum| number > *maximum)?;
    Some(format!("{} must be at most {maximum}", quoted(path)))
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use schemars::JsonSchema;
    use serde::Deserialize;
    use serde_json::{Value, json};

    use super::{parse, problem};
    use crate::{protocol::JsonObject, tools::schema::input_schema};

    #[derive(Debug, Deserialize, JsonSchema)]
    struct Letter {
        #[expect(dead_code, reason = "only deserialized")]
        letter: char,
    }

    #[rstest]
    #[case::named(json!({ "letter": 1 }), r#"invalid arguments: "letter" must be a string, not 1"#)]
    #[case::from_serde(json!({ "letter": "ab" }), r#"invalid arguments: invalid value: string "ab", expected a character"#)]
    #[case::unknown(json!({ "letter": "a", "extra": 1 }), r#"invalid arguments: "extra" is not in the schema"#)]
    fn bad_arguments_are_tool_errors(#[case] arguments: Value, #[case] message: &str) {
        let error = parse::<Letter>(&arguments, &input_schema::<Letter>("t")).unwrap_err();

        assert_eq!(error.to_string(), message);
    }

    #[test]
    fn arguments_that_fit_are_parsed() {
        let parsed = parse::<Letter>(&json!({ "letter": "a" }), &input_schema::<Letter>("t"));

        assert!(parsed.is_ok());
    }

    fn schema() -> JsonObject {
        serde_json::from_value(json!({
            "type": "object",
            "properties": {
                "count": { "type": "integer", "minimum": 1, "maximum": 100 },
                "ratio": { "type": "number" },
                "name": { "type": "string" },
                "flag": { "type": "boolean" },
                "limit": { "type": ["integer", "null"] },
                "sort": { "type": "string", "enum": ["newest", "oldest"] },
                "page": {
                    "type": "object",
                    "properties": { "size": { "type": "integer", "maximum": 50 } },
                    "required": ["size"]
                },
                "ids": { "type": "array", "items": { "type": "integer" } },
                "tags": { "type": "array" },
                "any": {},
                "odd": { "type": 7 },
                "set": { "type": "set" }
            },
            "required": ["count"]
        }))
        .unwrap()
    }

    #[rstest]
    #[case::fits(json!({ "count": 3 }), None)]
    #[case::missing(json!({}), Some(r#""count" is required"#))]
    #[case::string_for_integer(json!({ "count": "3" }), Some(r#""count" must be an integer, not a string"#))]
    #[case::float_for_integer(json!({ "count": 2.5 }), Some(r#""count" must be an integer, not 2.5"#))]
    #[case::bool_for_number(json!({ "count": 1, "ratio": true }), Some(r#""ratio" must be a number, not true"#))]
    #[case::number_for_string(json!({ "count": 1, "name": 5 }), Some(r#""name" must be a string, not 5"#))]
    #[case::null_for_boolean(json!({ "count": 1, "flag": null }), Some(r#""flag" must be true or false, not null"#))]
    #[case::nullable(json!({ "count": 1, "limit": "x" }), Some(r#""limit" must be an integer or null, not a string"#))]
    #[case::nullable_null(json!({ "count": 1, "limit": null }), None)]
    #[case::enum_value(json!({ "count": 1, "sort": "random" }), Some(r#""sort" must be one of "newest", "oldest""#))]
    #[case::below(json!({ "count": 0 }), Some(r#""count" must be at least 1"#))]
    #[case::above(json!({ "count": 101 }), Some(r#""count" must be at most 100"#))]
    #[case::nested(json!({ "count": 1, "page": { "size": 51 } }), Some(r#""page.size" must be at most 50"#))]
    #[case::nested_missing(json!({ "count": 1, "page": {} }), Some(r#""page.size" is required"#))]
    #[case::array_for_object(json!({ "count": 1, "page": [] }), Some(r#""page" must be an object, not an array"#))]
    #[case::object_for_array(json!({ "count": 1, "ids": {} }), Some(r#""ids" must be an array, not an object"#))]
    #[case::item(json!({ "count": 1, "ids": [1, "x"] }), Some(r#""ids[]" must be an integer, not a string"#))]
    #[case::items_unchecked(json!({ "count": 1, "tags": [1] }), None)]
    #[case::untyped(json!({ "count": 1, "any": "x" }), None)]
    #[case::type_not_a_name(json!({ "count": 1, "odd": "x" }), None)]
    #[case::unknown_type_name(json!({ "count": 1, "set": 1 }), Some(r#""set" must be set, not 1"#))]
    #[case::enum_member(json!({ "count": 1, "sort": "newest" }), None)]
    #[case::unbounded(json!({ "count": 1, "ratio": 1.5 }), None)]
    #[case::untyped_object(json!({ "count": 1, "any": {} }), None)]
    #[case::unknown(json!({ "count": 1, "extra": 1 }), None)]
    fn problems_name_the_argument(#[case] arguments: Value, #[case] reason: Option<&str>) {
        assert_eq!(problem("", &arguments, &schema()).as_deref(), reason);
    }
}
