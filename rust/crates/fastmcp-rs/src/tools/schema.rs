//! JSON Schemas for tool arguments and results.

use schemars::{JsonSchema, generate::SchemaSettings};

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
