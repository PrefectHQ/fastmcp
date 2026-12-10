//! The form schema that [`Context::elicit`](crate::Context::elicit) sends.

use std::fmt;

use schemars::{
    JsonSchema,
    generate::{SchemaGenerator, SchemaSettings},
    transform::AddNullable,
};
use serde::Deserialize;
use serde_json::Value;

use crate::protocol::{ElicitationSchema, JsonObject, PrimitiveSchemaDefinition};

/// What a form field may be, in the words of every error about one.
const FIELDS: &str = "strings, numbers, booleans, or enums of strings";

/// The form for `T`, with every field's schema written inline.  A form
/// field has no `$ref`, so an enum that schemars would put in `$defs` has
/// to be inlined to be a form field at all.
pub(crate) fn form_schema<T: JsonSchema>() -> Result<ElicitationSchema, FormError> {
    let schema = generator().into_root_schema_for::<T>();
    form(std::any::type_name::<T>(), schema.to_value())
}

/// A draft-07 generator that inlines subschemas and writes `nullable`
/// where a type allows `null`, as rmcp's own form generator does.
fn generator() -> SchemaGenerator {
    let mut settings = SchemaSettings::draft07();
    settings.inline_subschemas = true;
    settings.transforms = vec![Box::new(AddNullable::default())];
    settings.into_generator()
}

/// The form from the generated `schema` of the type named `form`.  It is
/// not generic, so one function record covers every outcome.
fn form(form: &'static str, schema: Value) -> Result<ElicitationSchema, FormError> {
    let mut root: JsonObject = serde_json::from_value(schema).unwrap_or_default();
    let properties = root.get_mut("properties").and_then(Value::as_object_mut);
    for (name, property) in properties.into_iter().flatten() {
        as_form_field(property);
        if PrimitiveSchemaDefinition::deserialize(&*property).is_err() {
            return Err(FormError::field(form, name));
        }
    }
    ElicitationSchema::from_json_schema(root)
        .ok()
        .ok_or(FormError::not_a_struct(form))
}

/// Rewrites what schemars generates into what a form field allows.  An
/// `Option` becomes an optional field with no `null` among its choices,
/// and an enum whose variants have doc comments, which schemars writes as
/// a `oneOf` of constants, becomes a plain enum of strings.
fn as_form_field(property: &mut Value) {
    let Value::Object(field) = property else {
        return;
    };
    field.remove("nullable");
    if let Some(Value::Array(choices)) = field.get_mut("enum") {
        choices.retain(|choice| !choice.is_null());
    }
    if let Some(choices) = field.get("oneOf").and_then(constants) {
        field.remove("oneOf");
        field.insert("type".to_owned(), Value::from("string"));
        field.insert("enum".to_owned(), Value::Array(choices));
    }
}

/// The `const` of each choice, when every choice is a string constant.
fn constants(choices: &Value) -> Option<Vec<Value>> {
    choices
        .as_array()?
        .iter()
        .map(|choice| choice.get("const").filter(|c| c.is_string()).cloned())
        .collect()
}

/// A type that cannot be a form.  It reaches the client as an unexpected
/// tool error, and the server logs it.
#[derive(Debug)]
pub(crate) struct FormError {
    form: &'static str,
    field: Option<String>,
}

impl FormError {
    fn field(form: &'static str, name: &str) -> Self {
        Self {
            form,
            field: Some(name.to_owned()),
        }
    }

    fn not_a_struct(form: &'static str) -> Self {
        Self { form, field: None }
    }
}

impl fmt::Display for FormError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let form = self.form;
        match &self.field {
            Some(field) => write!(
                f,
                "{form} cannot be an elicitation form: its field `{field}` is not one of the {FIELDS} that a form accepts"
            ),
            None => write!(
                f,
                "{form} cannot be an elicitation form: a form is a struct whose fields are {FIELDS}"
            ),
        }
    }
}

impl std::error::Error for FormError {}

#[cfg(test)]
mod tests {
    #![expect(dead_code, reason = "the types exist only for their schemas")]

    use rstest::rstest;
    use schemars::JsonSchema;
    use serde_json::{Value, json};

    use super::{FormError, form_schema};
    use crate::protocol::ElicitationSchema;

    #[derive(JsonSchema)]
    #[serde(rename_all = "lowercase")]
    enum Shelf {
        Top,
        Bottom,
    }

    #[derive(JsonSchema)]
    enum Described {
        /// The top shelf.
        Top,
        /// The bottom shelf.
        Bottom,
    }

    #[derive(JsonSchema)]
    struct Inner {
        x: i64,
    }

    #[derive(JsonSchema)]
    struct Fields {
        approve: bool,
        days: u32,
        note: Option<String>,
        shelf: Shelf,
        maybe: Option<Shelf>,
        described: Described,
    }

    #[derive(JsonSchema)]
    struct Untyped {
        anything: Value,
    }

    #[derive(JsonSchema)]
    struct Nested {
        approve: bool,
        inner: Inner,
    }

    /// The form for `T` as JSON, or the error's message.
    fn form<T: JsonSchema>() -> Result<Value, String> {
        shown(form_schema::<T>())
    }

    /// The properties of a form, or the error's message.  It is not
    /// generic, so one function record covers both outcomes.
    fn shown(form: Result<ElicitationSchema, FormError>) -> Result<Value, String> {
        match form {
            Ok(schema) => Ok(serde_json::to_value(schema).unwrap()["properties"].clone()),
            Err(error) => Err(error.to_string()),
        }
    }

    #[test]
    fn every_documented_field_type_is_a_form_field() {
        let enum_of = json!({ "type": "string", "enum": ["top", "bottom"] });

        let fields = form::<Fields>().unwrap();

        assert_eq!(
            fields,
            json!({
                "approve": { "type": "boolean" },
                "days": { "type": "integer", "minimum": 0 },
                "note": { "type": "string" },
                "shelf": enum_of,
                "maybe": enum_of,
                "described": { "type": "string", "enum": ["Top", "Bottom"] },
            })
        );
    }

    #[rstest]
    #[case::nested_struct(
        form::<Nested>,
        "fastmcp::elicitation::form::tests::Nested cannot be an elicitation form: its field `inner` is not one of the strings, numbers, booleans, or enums of strings that a form accepts"
    )]
    #[case::untyped_field(
        form::<Untyped>,
        "fastmcp::elicitation::form::tests::Untyped cannot be an elicitation form: its field `anything` is not one of the strings, numbers, booleans, or enums of strings that a form accepts"
    )]
    #[case::not_a_struct(
        form::<bool>,
        "bool cannot be an elicitation form: a form is a struct whose fields are strings, numbers, booleans, or enums of strings"
    )]
    #[case::any_json(
        form::<Value>,
        "serde_json::value::Value cannot be an elicitation form: a form is a struct whose fields are strings, numbers, booleans, or enums of strings"
    )]
    fn a_type_that_is_not_a_form_names_the_problem(
        #[case] form: fn() -> Result<Value, String>,
        #[case] message: &str,
    ) {
        assert_eq!(form(), Err(message.to_owned()));
    }
}
