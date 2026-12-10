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

/// Warns when an input schema is not an object.  It is not generic, so one
/// function record covers both outcomes in the coverage report.
fn checked_input(tool: &str, schema: JsonObject) -> JsonObject {
    if schema.get("type").and_then(|t| t.as_str()) != Some("object") {
        tracing::warn!(tool, "the tool's arguments are not a JSON object");
    }
    schema
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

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
}
