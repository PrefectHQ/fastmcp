//! JSON Schemas for tool arguments and results.

use schemars::{JsonSchema, generate::SchemaSettings};
use serde_json::Value;

use crate::protocol::JsonObject;

/// The draft 2020-12 schema for `T`, with subschemas inlined where they are
/// not recursive, and with the root `$schema` and `title` removed.  Some
/// hosts do not follow `$ref`, and the title is the name of a generated
/// struct, which means nothing to a model.
pub(crate) fn schema_for<T: JsonSchema>() -> JsonObject {
    let settings = SchemaSettings::draft2020_12().with(|s| s.inline_subschemas = true);
    let schema = settings.into_generator().into_root_schema_for::<T>();
    let mut object: JsonObject = serde_json::from_value(schema.to_value()).unwrap_or_default();
    object.remove("$schema");
    object.remove("title");
    object
}

/// The key that marks an output schema whose results are sent wrapped as
/// `{"result": value}`, as fastmcp for Python marks them.
pub(crate) const WRAP_RESULT: &str = "x-fastmcp-wrap-result";

/// The schema of a tool's structured content when it returns `T`.  The
/// protocol's structured content is an object, so a type whose schema is
/// not an object, such as an integer or a `Vec`, is listed as
/// `{"result": T}` with [`WRAP_RESULT`] set, and its values are sent the
/// same way.  A type whose schema is empty, such as `serde_json::Value`,
/// accepts any value and gets no output schema, as `Any` does in fastmcp
/// for Python.  These are the schemas Python lists for the same types.
pub(crate) fn output_schema<T: JsonSchema>() -> Option<JsonObject> {
    let schema = schema_for::<T>();
    (!schema.is_empty()).then(|| wrapped(schema))
}

/// `schema` itself when it describes an object, or else the object
/// `{"result": schema}`.  The `$ref`s inside the result's schema must
/// still resolve: the definitions move to the root, and a reference to the
/// root itself, which a recursive type has, becomes one to the result.
fn wrapped(schema: JsonObject) -> JsonObject {
    if is_object_schema(&schema) {
        return schema;
    }
    let mut schema = Value::Object(schema);
    point_root_refs_at_result(&mut schema);
    let definitions = ["$defs", "definitions"].map(|key| {
        let value = schema.as_object_mut().and_then(|object| object.remove(key));
        (key, value)
    });
    let mut wrapper = serde_json::json!({
        "type": "object",
        "properties": { "result": schema },
        "required": ["result"],
        WRAP_RESULT: true,
    });
    for (key, value) in definitions {
        if let Some(value) = value {
            wrapper[key] = value;
        }
    }
    serde_json::from_value(wrapper).unwrap_or_default()
}

/// Rewrites every `"$ref": "#"` in `schema` to the result's place in the
/// wrapper.
fn point_root_refs_at_result(schema: &mut Value) {
    match schema {
        Value::Object(object) => {
            for (key, value) in object.iter_mut() {
                if key == "$ref" && value == "#" {
                    *value = "#/properties/result".into();
                } else {
                    point_root_refs_at_result(value);
                }
            }
        }
        Value::Array(items) => items.iter_mut().for_each(point_root_refs_at_result),
        _ => {}
    }
}

/// The most `$ref`s [`is_object_schema`] follows from the root, which also
/// stops a reference cycle.
const MAX_REF_HOPS: usize = 32;

/// Whether `schema` describes an object, by the rule of fastmcp for
/// Python's `is_object_schema`: a `type` of `"object"`, or a list of types
/// that is `"object"` once `"null"` is left out; with no `type`, any
/// `properties`; and with neither, a local `$ref` to such a schema.
pub(crate) fn is_object_schema(schema: &JsonObject) -> bool {
    let root = Value::Object(schema.clone());
    is_object_at(&root, &root, 0)
}

fn is_object_at(schema: &Value, root: &Value, hops: usize) -> bool {
    match schema.get("type") {
        Some(Value::Array(types)) => {
            let types: Vec<_> = types
                .iter()
                .filter(|t| t.as_str() != Some("null"))
                .collect();
            return matches!(types.as_slice(), [only] if only.as_str() == Some("object"));
        }
        Some(other) => return other.as_str() == Some("object"),
        None => {}
    }
    if schema.get("properties").is_some() {
        return true;
    }
    let target = schema
        .get("$ref")
        .and_then(Value::as_str)
        .and_then(|reference| reference.strip_prefix('#'))
        .filter(|pointer| pointer.starts_with('/') && hops < MAX_REF_HOPS)
        .and_then(|pointer| root.pointer(pointer));
    target.is_some_and(|target| target.is_object() && is_object_at(target, root, hops + 1))
}

/// The schema for a tool's arguments, which MCP requires to be an object.
pub(crate) fn input_schema<T: JsonSchema>(tool: &str) -> JsonObject {
    checked_input(tool, schema_for::<T>())
}

/// Warns when an input schema is not an object, and closes an object that
/// does not say what other properties it allows, so that a client sees
/// that the tool refuses arguments it does not name.  It is not generic, so
/// one function record covers every outcome in the coverage report.
fn checked_input(tool: &str, mut schema: JsonObject) -> JsonObject {
    if schema.get("type").and_then(|t| t.as_str()) != Some("object") {
        tracing::warn!(tool, "the tool's arguments are not a JSON object");
    } else if !schema.contains_key("additionalProperties") {
        schema.insert("additionalProperties".to_owned(), false.into());
    }
    schema
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use schemars::JsonSchema;
    use serde_json::{Value, json};

    use super::input_schema;
    use crate::{protocol::JsonObject, server::logs::Logs};

    #[rstest]
    #[case::integer(input_schema::<i64>, vec!["the tool's arguments are not a JSON object"])]
    #[case::object(input_schema::<std::collections::BTreeMap<String, i64>>, vec![])]
    fn only_arguments_that_are_not_an_object_warn(
        #[case] schema: fn(&str) -> JsonObject,
        #[case] messages: Vec<&str>,
    ) {
        let (logs, _guard) = Logs::capture();

        schema("t");

        assert_eq!(logs.messages(), messages);
    }

    #[derive(JsonSchema)]
    #[expect(dead_code, reason = "the type exists only for its schema")]
    struct Named {
        name: String,
    }

    /// The `additionalProperties` of `T`'s input schema.
    fn additional<T: JsonSchema>() -> Option<Value> {
        input_schema::<T>("t").get("additionalProperties").cloned()
    }

    #[rstest]
    #[case::a_struct(additional::<Named>, Some(json!(false)))]
    #[case::a_map(additional::<std::collections::BTreeMap<String, i64>>, Some(json!({ "type": "integer", "format": "int64" })))]
    #[case::not_an_object(additional::<i64>, None)]
    fn a_struct_takes_only_its_own_fields(
        #[case] additional: fn() -> Option<Value>,
        #[case] expected: Option<Value>,
    ) {
        assert_eq!(additional(), expected);
    }
}
