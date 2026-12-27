//! Checking a client's answer to a form against the form that was sent.
//!
//! A client is untrusted, and a form is a promise to the handler: a string
//! of the length it asked for, one of the choices it listed.  The check
//! reads the form as JSON, the shape the client saw, so a handler that
//! asked with a hand-built schema gets the same guarantees.

use serde_json::Value;

use super::format;

/// `Ok` when `content` is an answer that `form` allows, and otherwise a
/// sentence that names the first field that breaks it.  Fields the form does
/// not name are not checked.
pub(crate) fn check(form: &Value, content: &Value) -> Result<(), String> {
    let Some(answer) = content.as_object() else {
        return Err("the answer is not an object".to_owned());
    };
    let required = form.get("required").and_then(Value::as_array);
    let missing = required.into_iter().flatten().filter_map(Value::as_str);
    if let Some(name) = missing.into_iter().find(|name| !answer.contains_key(*name)) {
        return Err(format!("the field `{name}` is missing"));
    }
    let fields = form.get("properties").and_then(Value::as_object);
    for (name, field) in fields.into_iter().flatten() {
        if let Some(value) = answer.get(name)
            && let Some(problem) = problem(field, value)
        {
            return Err(format!("the field `{name}` {problem}"));
        }
    }
    Ok(())
}

/// Why `value` is not an answer that `field` allows, if it is not.
fn problem(field: &Value, value: &Value) -> Option<String> {
    match field.get("type").and_then(Value::as_str) {
        Some("string") => string_problem(field, value),
        Some("integer") => number_problem(field, value, is_integer(value), "an integer"),
        Some("number") => number_problem(field, value, value.is_number(), "a number"),
        Some("boolean") => (!value.is_boolean()).then(|| "is not a boolean".to_owned()),
        Some("array") => array_problem(field, value),
        _ => None,
    }
}

fn is_integer(value: &Value) -> bool {
    value.is_i64() || value.is_u64() || value.as_f64().is_some_and(|n| n.fract() == 0.0)
}

fn string_problem(field: &Value, value: &Value) -> Option<String> {
    let Some(text) = value.as_str() else {
        return Some("is not a string".to_owned());
    };
    let length = u64::try_from(text.chars().count()).unwrap_or(u64::MAX);
    if let Some(least) = limit(field, "minLength")
        && length < least
    {
        return Some(format!("is shorter than {least} characters"));
    }
    if let Some(most) = limit(field, "maxLength")
        && length > most
    {
        return Some(format!("is longer than {most} characters"));
    }
    let format = field.get("format").and_then(Value::as_str);
    if let Some(problem) = format.and_then(|format| format::problem(format, text)) {
        return Some(problem);
    }
    let choices = choices(field);
    (choices.is_some_and(|choices| !choices.contains(&text)))
        .then(|| "is not one of the choices the form listed".to_owned())
}

fn number_problem(field: &Value, value: &Value, right_type: bool, kind: &str) -> Option<String> {
    if !right_type {
        return Some(format!("is not {kind}"));
    }
    let number = value.as_f64().unwrap_or_default();
    if let Some(least) = field.get("minimum").and_then(Value::as_f64)
        && number < least
    {
        return Some(format!("is below the minimum {least}"));
    }
    let most = field.get("maximum").and_then(Value::as_f64)?;
    (number > most).then(|| format!("is above the maximum {most}"))
}

fn array_problem(field: &Value, value: &Value) -> Option<String> {
    let Some(items) = value.as_array() else {
        return Some("is not a list".to_owned());
    };
    let count = u64::try_from(items.len()).unwrap_or(u64::MAX);
    if let Some(least) = limit(field, "minItems")
        && count < least
    {
        return Some(format!("has fewer than {least} items"));
    }
    if let Some(most) = limit(field, "maxItems")
        && count > most
    {
        return Some(format!("has more than {most} items"));
    }
    let allowed = field.get("items").and_then(choices);
    let outside = items.iter().any(|item| {
        let text = item.as_str();
        allowed
            .as_ref()
            .is_some_and(|allowed| text.is_none_or(|text| !allowed.contains(&text)))
    });
    outside.then(|| "has an item that is not one of the choices the form listed".to_owned())
}

/// A non-negative integer limit of `field`.
fn limit(field: &Value, name: &str) -> Option<u64> {
    field.get(name).and_then(Value::as_u64)
}

/// The values a field offers: its `enum`, or the `const` of each entry of
/// its `oneOf` or `anyOf`.  `None` when the field offers no choices.
fn choices(field: &Value) -> Option<Vec<&str>> {
    if let Some(values) = field.get("enum").and_then(Value::as_array) {
        return Some(values.iter().filter_map(Value::as_str).collect());
    }
    let entries = ["oneOf", "anyOf"]
        .into_iter()
        .find_map(|name| field.get(name)?.as_array())?;
    Some(
        entries
            .iter()
            .filter_map(|entry| entry.get("const").and_then(Value::as_str))
            .collect(),
    )
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::{Value, json};

    use super::check;

    fn form() -> Value {
        json!({
            "type": "object",
            "properties": {
                "ratio": { "type": "number", "minimum": 0.5, "maximum": 2 },
                "count": { "type": "integer", "minimum": 1 },
                "when": { "type": "string", "enum": ["now", "later"] },
                "flag": { "type": "boolean" },
                "tags": { "type": "array", "items": { "type": "string" } },
                "other": { "type": "object" },
                "loose": {},
            },
            "required": ["flag"],
        })
    }

    #[rstest]
    #[case::fine(json!({ "flag": true, "ratio": 1.5, "count": 3, "when": "now", "tags": ["a"] }), Ok(()))]
    #[case::whole_float_is_an_integer(json!({ "flag": true, "count": 3.0 }), Ok(()))]
    #[case::unknown_field_is_ignored(json!({ "flag": true, "extra": 1 }), Ok(()))]
    #[case::fields_without_a_known_type_are_not_checked(
        json!({ "flag": true, "other": 1, "loose": 1 }),
        Ok(())
    )]
    #[case::items_with_no_choices(json!({ "flag": true, "tags": ["a", 5] }), Ok(()))]
    #[case::below(
        json!({ "flag": true, "ratio": 0.1 }),
        Err("the field `ratio` is below the minimum 0.5")
    )]
    #[case::above(
        json!({ "flag": true, "ratio": 3 }),
        Err("the field `ratio` is above the maximum 2")
    )]
    #[case::not_a_number(
        json!({ "flag": true, "ratio": "1" }),
        Err("the field `ratio` is not a number")
    )]
    #[case::no_maximum(json!({ "flag": true, "count": 1000 }), Ok(()))]
    #[case::boolean(
        json!({ "flag": "yes" }),
        Err("the field `flag` is not a boolean")
    )]
    #[case::choice(
        json!({ "flag": true, "when": "never" }),
        Err("the field `when` is not one of the choices the form listed")
    )]
    #[case::required(json!({}), Err("the field `flag` is missing"))]
    #[case::object(json!([]), Err("the answer is not an object"))]
    fn an_answer_is_checked_against_the_form(
        #[case] answer: Value,
        #[case] outcome: Result<(), &str>,
    ) {
        assert_eq!(check(&form(), &answer), outcome.map_err(str::to_owned));
    }

    #[test]
    fn a_form_with_no_fields_accepts_any_object() {
        assert_eq!(check(&json!({}), &json!({ "a": 1 })), Ok(()));
    }
}
