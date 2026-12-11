//! The form schema that [`Context::elicit`](crate::Context::elicit) sends.

use std::fmt;

use schemars::{
    JsonSchema,
    generate::{SchemaGenerator, SchemaSettings},
    transform::AddNullable,
};
use serde::Deserialize;
use serde_json::{Map, Value, json};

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
pub(crate) fn form(form: &'static str, schema: Value) -> Result<ElicitationSchema, FormError> {
    let mut root: JsonObject = serde_json::from_value(schema).unwrap_or_default();
    let properties = root.get_mut("properties").and_then(Value::as_object_mut);
    for (name, property) in properties.into_iter().flatten() {
        as_form_field(property);
        if let Some(reason) = refused(property) {
            return Err(FormError::refused(form, name, reason));
        }
        if PrimitiveSchemaDefinition::deserialize(&*property).is_err() {
            return Err(FormError::field(form, name));
        }
    }
    ElicitationSchema::from_json_schema(root)
        .ok()
        .ok_or(FormError::not_a_struct(form))
}

/// Rewrites what schemars generates into what a form field allows.  An
/// `Option` becomes an optional field with no `null` among its choices.  An
/// enum whose variants have no titles becomes a plain enum of strings, and
/// one whose variants have titles (`#[schemars(title = "...")]`) becomes a
/// titled enum.  A list of such an enum becomes a multi-select field.
fn as_form_field(property: &mut Value) {
    let Value::Object(field) = property else {
        return;
    };
    unwrap_option(field);
    field.remove("nullable");
    as_choices(field);
    if let Some(Value::Object(items)) = field.get_mut("items") {
        as_choices(items);
        if let Some(titled) = items.remove("oneOf") {
            items.insert("anyOf".to_owned(), titled);
        }
    }
}

/// Replaces the `anyOf` that schemars writes for an `Option` of a type with
/// a subschema, `[the type, null]`, by the type's subschema, keeping the
/// outer keys such as `description`.
fn unwrap_option(field: &mut Map<String, Value>) {
    let Some(Value::Array(alternatives)) = field.get("anyOf") else {
        return;
    };
    let is_null = |alternative: &Value| alternative.get("const") == Some(&Value::Null);
    let [some] = &alternatives
        .iter()
        .filter(|alternative| !is_null(alternative))
        .collect::<Vec<_>>()[..]
    else {
        return;
    };
    let Value::Object(mut inner) = (*some).clone() else {
        return;
    };
    field.remove("anyOf");
    inner.append(field);
    *field = inner;
}

/// Rewrites the choices of `field`: drops `null` from a plain enum, and
/// turns a `oneOf` of string constants into a titled `oneOf` of
/// `const` and `title`, or into a plain enum when no choice has a title.
fn as_choices(field: &mut Map<String, Value>) {
    if let Some(Value::Array(choices)) = field.get_mut("enum") {
        choices.retain(|choice| !choice.is_null());
    }
    let Some(choices) = field.get("oneOf").and_then(constants) else {
        return;
    };
    field.remove("oneOf");
    field.insert("type".to_owned(), Value::from("string"));
    if choices.iter().any(|(_, title)| title.is_some()) {
        let titled = choices.into_iter().map(|(value, title)| {
            let title = title.unwrap_or_else(|| value.clone());
            json!({ "const": value, "title": title })
        });
        field.insert("oneOf".to_owned(), Value::Array(titled.collect()));
    } else {
        let values = choices.into_iter().map(|(value, _)| Value::from(value));
        field.insert("enum".to_owned(), Value::Array(values.collect()));
    }
}

/// The value and the title of each choice, when every choice is a string
/// constant or an enum of strings, as schemars writes the variants with no
/// title together.
fn constants(choices: &Value) -> Option<Vec<(String, Option<String>)>> {
    let mut found = Vec::new();
    for choice in choices.as_array()? {
        let title = choice.get("title").and_then(Value::as_str);
        let values = match (choice.get("const"), choice.get("enum")) {
            (Some(value), _) => vec![value],
            (None, Some(Value::Array(values))) => values.iter().collect(),
            (None, _) => return None,
        };
        for value in values {
            let text = value.as_str()?;
            found.push((text.to_owned(), title.map(str::to_owned)));
        }
    }
    Some(found)
}

/// The formats the protocol allows a string field.
const FORMATS: [&str; 4] = ["email", "uri", "date", "date-time"];

/// Why a field's constraints cannot go in a form, when they cannot: a
/// `format` the protocol does not define, or a minimum above its maximum.
/// A client rejects such a form, so the server refuses it first.
fn refused(field: &Value) -> Option<String> {
    let format = field.get("format").and_then(Value::as_str);
    let is_string = field.get("type") == Some(&Value::from("string"));
    if let Some(format) = format.filter(|f| is_string && !FORMATS.contains(f)) {
        return Some(format!(
            "the format {format:?}, which a form does not allow (email, uri, date, and date-time are the only ones)"
        ));
    }
    [
        ("minLength", "maxLength"),
        ("minimum", "maximum"),
        ("minItems", "maxItems"),
    ]
    .into_iter()
    .find_map(|(least, most)| {
        let least_value = field.get(least).and_then(Value::as_f64);
        let most_value = field.get(most).and_then(Value::as_f64);
        match (least_value, most_value) {
            (Some(low), Some(high)) if low > high => {
                Some(format!("{least} {low} above {most} {high}"))
            }
            _ => None,
        }
    })
}

/// A type that cannot be a form.  It reaches the client as an unexpected
/// tool error, and the server logs it.
#[derive(Debug)]
pub(crate) struct FormError {
    form: &'static str,
    field: Option<String>,
    reason: Option<String>,
}

impl FormError {
    fn field(form: &'static str, name: &str) -> Self {
        Self {
            form,
            field: Some(name.to_owned()),
            reason: None,
        }
    }

    fn refused(form: &'static str, name: &str, reason: String) -> Self {
        Self {
            reason: Some(reason),
            ..Self::field(form, name)
        }
    }

    fn not_a_struct(form: &'static str) -> Self {
        Self {
            form,
            field: None,
            reason: None,
        }
    }
}

impl fmt::Display for FormError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let form = self.form;
        match (&self.field, &self.reason) {
            (Some(field), Some(reason)) => {
                write!(
                    f,
                    "{form} cannot be an elicitation form: its field `{field}` has {reason}"
                )
            }
            (Some(field), None) => write!(
                f,
                "{form} cannot be an elicitation form: its field `{field}` is not one of the {FIELDS} that a form accepts"
            ),
            (None, _) => write!(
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
    enum Titled {
        #[schemars(title = "The top")]
        Top,
        #[schemars(title = "The bottom")]
        Bottom,
    }

    #[derive(JsonSchema)]
    enum Mixed {
        #[schemars(title = "The top")]
        Top,
        Bottom,
    }

    #[derive(JsonSchema)]
    struct Choices {
        shelf: Titled,
        maybe: Option<Titled>,
        shelves: Vec<Titled>,
        plain: Vec<Shelf>,
        maybe_plain: Option<Vec<Shelf>>,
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

    #[test]
    fn titled_variants_make_titled_choices_and_lists_make_multi_selects() {
        let titled = json!([
            { "const": "Top", "title": "The top" },
            { "const": "Bottom", "title": "The bottom" },
        ]);
        let plain = json!({ "type": "string", "enum": ["top", "bottom"] });

        let fields = form::<Choices>().unwrap();

        assert_eq!(
            fields,
            json!({
                "shelf": { "type": "string", "oneOf": titled },
                "maybe": { "type": "string", "oneOf": titled },
                "shelves": { "type": "array", "items": { "anyOf": titled } },
                "plain": { "type": "array", "items": { "type": "string", "enum": ["top", "bottom"] } },
                "maybe_plain": { "type": "array", "items": plain },
            })
        );
    }

    #[derive(JsonSchema)]
    struct MixedForm {
        shelf: Mixed,
    }

    #[test]
    fn a_variant_with_no_title_among_titled_ones_shows_its_value() {
        let fields = form::<MixedForm>().unwrap();

        // schemars lists the variants without a title first.
        assert_eq!(
            fields["shelf"]["oneOf"],
            json!([
                { "const": "Bottom", "title": "Bottom" },
                { "const": "Top", "title": "The top" },
            ])
        );
    }

    /// The outcome of a form with one field `a` whose schema is `field`.
    fn field_form(field: &Value) -> Result<Value, String> {
        let schema = json!({ "type": "object", "properties": { "a": field } });
        shown(super::form("a form", schema))
    }

    #[rstest]
    #[case::two_alternatives(json!({ "anyOf": [{ "type": "string" }, { "type": "integer" }] }))]
    #[case::alternative_that_is_not_a_schema_object(json!({ "anyOf": [true, { "const": null }] }))]
    #[case::choice_with_no_value(json!({ "oneOf": [{ "type": "string" }] }))]
    #[case::choice_that_is_a_number(json!({ "oneOf": [{ "const": 1 }] }))]
    #[case::choices_that_are_not_a_list(json!({ "oneOf": "stg" }))]
    fn a_field_schema_that_is_not_choices_is_left_as_it_is(#[case] field: Value) {
        assert_eq!(
            field_form(&field),
            Err("a form cannot be an elicitation form: its field `a` is not one of the strings, numbers, booleans, or enums of strings that a form accepts".to_owned())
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

    #[rstest]
    #[case::format(json!({ "type": "string", "format": "uuid" }), "the format \"uuid\"")]
    #[case::length(json!({ "type": "string", "minLength": 5, "maxLength": 2 }), "minLength 5 above maxLength 2")]
    #[case::range(json!({ "type": "integer", "minimum": 5, "maximum": 2 }), "minimum 5 above maximum 2")]
    #[case::items(json!({ "type": "array", "minItems": 3, "maxItems": 1 }), "minItems 3 above maxItems 1")]
    fn a_field_with_limits_a_form_cannot_have_is_refused(
        #[case] field: Value,
        #[case] start: &str,
    ) {
        let reason = super::refused(&field).unwrap();

        assert!(reason.starts_with(start), "{reason}");
    }

    #[rstest]
    #[case::refused_field(
        FormError { form: "a form", field: Some("a".into()), reason: Some("a limit".into()) },
        "a form cannot be an elicitation form: its field `a` has a limit"
    )]
    #[case::unsupported_field(
        FormError { form: "a form", field: Some("a".into()), reason: None },
        "a form cannot be an elicitation form: its field `a` is not one of the strings, numbers, booleans, or enums of strings that a form accepts"
    )]
    #[case::not_a_struct(
        FormError { form: "a form", field: None, reason: None },
        "a form cannot be an elicitation form: a form is a struct whose fields are strings, numbers, booleans, or enums of strings"
    )]
    fn a_form_error_says_which_part_is_wrong(#[case] error: FormError, #[case] message: &str) {
        assert_eq!(error.to_string(), message);
    }
}
