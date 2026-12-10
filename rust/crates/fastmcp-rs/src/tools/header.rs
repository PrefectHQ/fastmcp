//! Checks of the `x-mcp-header` annotations in a tool's input schema.
//!
//! A client sends an annotated argument in an `Mcp-Param-<name>` header, so
//! the annotation has to name a valid header and sit on a property whose
//! value fits in one.  A conforming client drops a tool whose annotation
//! breaks these rules from the list it shows, so the server refuses to start
//! with one.

use std::collections::HashSet;

use serde_json::Value;

use crate::protocol::JsonObject;

const KEY: &str = "x-mcp-header";

/// Keywords whose values are instance data, not subschemas.
const DATA_KEYWORDS: [&str; 5] = ["default", "const", "enum", "examples", "dependentRequired"];

/// The first reason `schema`'s annotations are not valid, or `Ok` when they
/// all are.  An annotation must be a non-empty HTTP token that no other
/// annotation repeats, ignoring case, and its property must be a string,
/// integer, or boolean reached from the root through `properties` alone.
pub(crate) fn check(schema: &JsonObject) -> Result<(), String> {
    let mut annotated = Vec::new();
    collect(schema.get("properties"), &mut Vec::new(), &mut annotated);
    let elsewhere = count(&Value::Object(schema.clone())) - annotated.len();
    if elsewhere > 0 {
        return Err(format!(
            "{KEY} must sit on a property reached through `properties` alone, \
             and not on the schema root, an array item, or a map value"
        ));
    }
    let mut seen = HashSet::new();
    for (path, property) in annotated {
        let header = property
            .get(KEY)
            .and_then(Value::as_str)
            .unwrap_or_default();
        let name = path.join(".");
        if header.is_empty() || !header.chars().all(is_token_char) {
            return Err(format!(
                "{name}: {KEY} must be a non-empty HTTP token, not {}",
                property[KEY]
            ));
        }
        if !seen.insert(header.to_ascii_lowercase()) {
            return Err(format!(
                "{name}: {KEY} `{header}` repeats another property's"
            ));
        }
        if !primitive(property) {
            return Err(format!(
                "{name}: {KEY} needs a string, integer, or boolean property, \
                 and the HTTP header cannot hold a number"
            ));
        }
    }
    Ok(())
}

/// Each property that has the annotation, with its path from the root.
fn collect<'a>(
    properties: Option<&'a Value>,
    path: &mut Vec<&'a str>,
    out: &mut Vec<(Vec<&'a str>, &'a Value)>,
) {
    let Some(Value::Object(properties)) = properties else {
        return;
    };
    for (name, property) in properties {
        path.push(name);
        if property.get(KEY).is_some() {
            out.push((path.clone(), property));
        }
        collect(property.get("properties"), path, out);
        path.pop();
    }
}

/// How many annotations `schema` has anywhere.  The values of `properties`
/// are subschemas whatever their names, and the values of the data
/// keywords are skipped.
fn count(schema: &Value) -> usize {
    match schema {
        Value::Object(object) => object
            .iter()
            .filter(|(key, _)| !DATA_KEYWORDS.contains(&key.as_str()))
            .map(|(key, value)| match (key.as_str(), value) {
                ("properties", Value::Object(properties)) => properties.values().map(count).sum(),
                _ => usize::from(key == KEY) + count(value),
            })
            .sum(),
        Value::Array(items) => items.iter().map(count).sum(),
        _ => 0,
    }
}

/// Whether the property's `type` is a string, integer, or boolean, possibly
/// with `null`, which an absent argument stands in for.
fn primitive(property: &Value) -> bool {
    let types = match property.get("type") {
        Some(Value::String(one)) => vec![one.as_str()],
        Some(Value::Array(many)) => many.iter().filter_map(Value::as_str).collect(),
        _ => Vec::new(),
    };
    let wanted = |kind: &&str| ["string", "integer", "boolean"].contains(kind);
    types.iter().any(wanted) && types.iter().all(|kind| wanted(kind) || *kind == "null")
}

/// RFC 9110 token characters, the ones a header name can hold.
fn is_token_char(c: char) -> bool {
    c.is_ascii_alphanumeric() || "!#$%&'*+-.^_`|~".contains(c)
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::{Value, json};

    use super::check;

    fn schema(properties: &Value) -> crate::protocol::JsonObject {
        let schema = json!({ "type": "object", "properties": properties });
        serde_json::from_value(schema).unwrap()
    }

    #[rstest]
    #[case::string(json!({ "a": { "type": "string", "x-mcp-header": "Region" } }))]
    #[case::integer(json!({ "a": { "type": "integer", "x-mcp-header": "Count" } }))]
    #[case::boolean(json!({ "a": { "type": "boolean", "x-mcp-header": "Flag" } }))]
    #[case::optional_string(json!({ "a": { "type": ["string", "null"], "x-mcp-header": "Region" } }))]
    #[case::nested(json!({ "a": { "type": "object", "properties": { "b": { "type": "string", "x-mcp-header": "Deep" } } } }))]
    #[case::none(json!({ "a": { "type": "number" } }))]
    #[case::property_named_like_a_keyword(json!({ "enum": { "type": "string", "x-mcp-header": "Kind" } }))]
    #[case::annotation_text_in_a_default(json!({ "a": { "type": "object", "default": { "x-mcp-header": 1 } } }))]
    fn valid_annotations_pass(#[case] properties: Value) {
        assert_eq!(check(&schema(&properties)), Ok(()));
    }

    #[rstest]
    #[case::number(json!({ "a": { "type": "number", "x-mcp-header": "Ratio" } }), "needs a string, integer, or boolean")]
    #[case::object(json!({ "a": { "type": "object", "x-mcp-header": "Obj" } }), "needs a string, integer, or boolean")]
    #[case::no_type(json!({ "a": { "x-mcp-header": "Any" } }), "needs a string, integer, or boolean")]
    #[case::empty(json!({ "a": { "type": "string", "x-mcp-header": "" } }), "non-empty HTTP token")]
    #[case::not_a_string(json!({ "a": { "type": "string", "x-mcp-header": 1 } }), "non-empty HTTP token")]
    #[case::not_a_token(json!({ "a": { "type": "string", "x-mcp-header": "Bad Name" } }), "non-empty HTTP token")]
    #[case::repeated(json!({ "a": { "type": "string", "x-mcp-header": "Region" }, "b": { "type": "string", "x-mcp-header": "region" } }), "repeats another")]
    #[case::in_an_array(json!({ "a": { "type": "array", "items": { "type": "string", "x-mcp-header": "Item" } } }), "`properties` alone")]
    fn invalid_annotations_say_why(#[case] properties: Value, #[case] reason: &str) {
        let error = check(&schema(&properties)).unwrap_err();

        assert!(error.contains(reason), "{error}");
    }

    #[test]
    fn an_annotation_on_the_root_is_refused() {
        let root = json!({ "type": "object", "x-mcp-header": "Root", "properties": {} });

        let error = check(&serde_json::from_value(root).unwrap()).unwrap_err();

        assert!(error.contains("`properties` alone"), "{error}");
    }
}
