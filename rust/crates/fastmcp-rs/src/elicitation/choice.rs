//! The choices of [`Context::elicit_choice`](crate::Context::elicit_choice)
//! and [`Context::elicit_choices`](crate::Context::elicit_choices), and the
//! form they send.

use std::collections::HashSet;

use serde_json::{Value, json};

use super::form::{self, FormError};
use crate::protocol::ElicitationSchema;

/// One option of a choice question: `value` is what the handler gets back,
/// and `title` is what the user sees.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Choice {
    value: String,
    title: Option<String>,
}

impl Choice {
    /// A choice that shows its own value to the user.
    pub fn new(value: impl Into<String>) -> Self {
        Self {
            value: value.into(),
            title: None,
        }
    }

    /// A choice that shows `title` to the user and gives `value` to the
    /// handler.
    pub fn titled(value: impl Into<String>, title: impl Into<String>) -> Self {
        Self {
            value: value.into(),
            title: Some(title.into()),
        }
    }

    fn entry(&self) -> Value {
        let title = self.title.as_deref().unwrap_or(&self.value);
        json!({ "const": self.value, "title": title })
    }
}

/// A list of choices that cannot be a form field.
#[derive(Debug)]
pub(crate) enum ChoiceError {
    Empty,
    EmptyValue,
    Repeated(String),
    Form(FormError),
}

impl std::fmt::Display for ChoiceError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::Empty => f.write_str("a choice question needs at least one choice"),
            Self::EmptyValue => f.write_str("a choice has an empty value"),
            Self::Repeated(value) => write!(f, "the choice {value:?} is listed twice"),
            Self::Form(error) => error.fmt(f),
        }
    }
}

impl std::error::Error for ChoiceError {}

/// The form with one field named `value`, which picks one of `choices`, or
/// any number of them when `multiple` is set.
pub(crate) fn choice_form(
    multiple: bool,
    choices: &[Choice],
) -> Result<ElicitationSchema, ChoiceError> {
    if choices.is_empty() {
        return Err(ChoiceError::Empty);
    }
    let mut seen = HashSet::new();
    for choice in choices {
        if choice.value.is_empty() {
            return Err(ChoiceError::EmptyValue);
        }
        if !seen.insert(choice.value.as_str()) {
            return Err(ChoiceError::Repeated(choice.value.clone()));
        }
    }
    let entries: Vec<Value> = choices.iter().map(Choice::entry).collect();
    let field = if multiple {
        json!({ "type": "array", "items": { "anyOf": entries } })
    } else {
        json!({ "type": "string", "oneOf": entries })
    };
    let schema = json!({
        "type": "object",
        "properties": { "value": field },
        "required": ["value"],
    });
    form::form("a choice question", schema).map_err(ChoiceError::Form)
}

#[cfg(test)]
mod tests {
    use serde_json::json;

    use rstest::rstest;

    use super::{ChoiceError, form};

    #[rstest]
    #[case::empty(ChoiceError::Empty, "a choice question needs at least one choice")]
    #[case::empty_value(ChoiceError::EmptyValue, "a choice has an empty value")]
    #[case::repeated(ChoiceError::Repeated("stg".into()), "the choice \"stg\" is listed twice")]
    fn a_choice_error_says_what_is_wrong(#[case] error: ChoiceError, #[case] message: &str) {
        assert_eq!(error.to_string(), message);
    }

    #[test]
    fn a_form_error_keeps_its_message() {
        let schema = json!({ "properties": { "nested": { "type": "object" } } });
        let error = form::form("choices", schema).unwrap_err();

        assert_eq!(
            ChoiceError::Form(error).to_string(),
            "choices cannot be an elicitation form: its field `nested` is not one of the strings, numbers, booleans, or enums of strings that a form accepts"
        );
    }
}
