//! Prompt arguments, which clients send as strings.

use std::str::FromStr;

use schemars::JsonSchema;
use serde::de::DeserializeOwned;
use serde_json::Value;

use super::{Prompt, PromptError};
use crate::{
    Context, Json,
    completion::{self, Completer, CompletionRequest, IntoCompletion},
    protocol::JsonObject,
    tools::schema::schema_for,
};

/// A type a prompt parameter can have.
///
/// MCP sends prompt arguments as strings.  `String` takes the text as it
/// is; integers, floats, and `bool` parse it with [`FromStr`]; [`Json<T>`]
/// decodes it as JSON; and `Option<T>` makes the argument optional.
#[diagnostic::on_unimplemented(
    message = "`{Self}` cannot be a prompt argument",
    note = "use String, an integer, a float, bool, Option<T>, or Json<T> for a JSON-encoded value"
)]
pub trait PromptArgument: Sized {
    /// Reads the argument from the value the client sent, or from `None`
    /// when the client sent none.  The error is the reason, which the client
    /// sees after the argument's name.
    ///
    /// # Errors
    ///
    /// Returns the reason when the value is missing or cannot be read.
    fn from_argument(value: Option<&Value>) -> Result<Self, String>;

    /// Whether a client must send the argument.
    fn required() -> bool {
        true
    }

    /// The JSON Schema of the value, which the argument's description
    /// shows to clients.  `None` for plain text.
    fn schema() -> Option<JsonObject>;
}

/// The arguments of one prompt request, by name.
#[derive(Clone, Debug, Default)]
pub struct Arguments(JsonObject);

impl Arguments {
    pub(crate) fn new(arguments: Option<JsonObject>) -> Self {
        Self(arguments.unwrap_or_default())
    }

    /// The argument named `name`, read as `T`.
    ///
    /// # Errors
    ///
    /// Returns an invalid-params error naming the argument when it is
    /// missing and required, or cannot be read as `T`.
    pub fn get<T: PromptArgument>(&self, name: &str) -> Result<T, PromptError> {
        T::from_argument(self.0.get(name)).map_err(|reason| PromptError::argument(name, &reason))
    }
}

impl Prompt {
    /// Completes the argument named `argument`: while a user types its
    /// value, a client asks for candidates with `completion/complete`, and
    /// `completer` answers with the ones that match the
    /// [`value`](CompletionRequest::value) so far.  It may use the other
    /// arguments the user has already chosen, in
    /// [`arguments`](CompletionRequest::arguments).
    ///
    /// The completer returns a list of strings or a
    /// [`Completion`](crate::completion::Completion), and a response holds
    /// at most 100 values.  Registering a prompt that completes an
    /// argument it does not declare logs a warning.
    #[must_use]
    pub fn complete<F, Fut, R>(mut self, argument: impl Into<String>, completer: F) -> Prompt
    where
        F: Fn(Context, CompletionRequest) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = R> + Send + 'static,
        R: IntoCompletion,
    {
        self.completers
            .insert(argument.into(), completion::completer(completer));
        self
    }

    /// A human-readable title for the argument named `argument`, which
    /// [`Prompt::argument`] declares, before or after this call.  Registering
    /// a prompt that titles an argument it does not declare logs a warning.
    #[must_use]
    pub fn argument_title(
        mut self,
        argument: impl Into<String>,
        title: impl Into<String>,
    ) -> Prompt {
        self.titles.push((argument.into(), title.into()));
        self
    }

    /// The prompt with its argument titles set on the arguments it
    /// declares, and a warning for each title of an argument it does not.
    pub(super) fn titled(mut self) -> Prompt {
        for (argument, title) in std::mem::take(&mut self.titles) {
            let mut declared = self.definition.arguments.iter_mut().flatten();
            if let Some(found) = declared.find(|declared| declared.name == argument) {
                found.title = Some(title);
            } else {
                tracing::warn!(
                    prompt = self.name(),
                    argument,
                    "the prompt has no such argument to title"
                );
            }
        }
        self
    }

    pub(crate) fn completer(&self, argument: &str) -> Option<Completer> {
        self.completers.get(argument)
    }

    pub(super) fn completes(&self) -> bool {
        !self.completers.is_empty()
    }

    /// Warns about each argument that has a completer but that the prompt
    /// does not declare, which no client can ask about.
    pub(super) fn warn_undeclared_completers(&self) {
        let arguments = self.definition.arguments.iter().flatten();
        let declared: Vec<&str> = arguments.map(|argument| argument.name.as_str()).collect();
        for argument in self.completers.undeclared(&declared) {
            tracing::warn!(
                prompt = self.name(),
                argument,
                "the prompt completes an argument it does not declare"
            );
        }
    }
}

/// The argument's text.  A client should send a string, and any other JSON
/// value is read as its JSON text.
fn text(value: Option<&Value>) -> Result<String, String> {
    match value {
        Some(Value::String(text)) => Ok(text.clone()),
        Some(other) => Ok(other.to_string()),
        None => Err("is required".to_owned()),
    }
}

/// The argument's text parsed as `T`.  `expected` says what the text must
/// be, for the error the client sees when it does not parse.
fn parsed<T: FromStr>(value: Option<&Value>, expected: &str) -> Result<T, String> {
    let text = text(value)?;
    text.parse().map_err(|_| unreadable(expected, &text))
}

fn unreadable(expected: &str, text: &str) -> String {
    format!("must be {expected}, not {text:?}")
}

impl PromptArgument for String {
    fn from_argument(value: Option<&Value>) -> Result<Self, String> {
        text(value)
    }

    fn schema() -> Option<JsonObject> {
        None
    }
}

macro_rules! parsed_arguments {
    ($($ty:ty => $expected:literal),* $(,)?) => {$(
        impl PromptArgument for $ty {
            fn from_argument(value: Option<&Value>) -> Result<Self, String> {
                parsed(value, $expected)
            }

            fn schema() -> Option<JsonObject> {
                Some(schema_for::<Self>())
            }
        }
    )*};
}

parsed_arguments!(
    bool => "true or false",
    i8 => "an integer from -128 to 127",
    i16 => "an integer from -32768 to 32767",
    i32 => "an integer from -2147483648 to 2147483647",
    i64 => "an integer",
    i128 => "an integer",
    isize => "an integer",
    u8 => "an integer from 0 to 255",
    u16 => "an integer from 0 to 65535",
    u32 => "an integer from 0 to 4294967295",
    u64 => "an integer of at least 0",
    u128 => "an integer of at least 0",
    usize => "an integer of at least 0",
    f32 => "a number",
    f64 => "a number",
);

impl<T: PromptArgument> PromptArgument for Option<T> {
    fn from_argument(value: Option<&Value>) -> Result<Self, String> {
        value.map(|value| T::from_argument(Some(value))).transpose()
    }

    fn required() -> bool {
        false
    }

    fn schema() -> Option<JsonObject> {
        T::schema()
    }
}

impl<T: DeserializeOwned + JsonSchema> PromptArgument for Json<T> {
    fn from_argument(value: Option<&Value>) -> Result<Self, String> {
        let text = text(value)?;
        serde_json::from_str(&text)
            .map(Json)
            .map_err(|_| unreadable("JSON that matches the schema in its description", &text))
    }

    fn schema() -> Option<JsonObject> {
        Some(schema_for::<T>())
    }
}

/// The description a client sees for an argument: the author's text, then
/// for a typed argument the schema its value must match, as the Python
/// port writes it.
pub(crate) fn describe(description: Option<&str>, schema: Option<JsonObject>) -> Option<String> {
    let Some(schema) = schema else {
        return description.map(str::to_owned);
    };
    let note = format!(
        "Provide a value matching the following JSON schema: {}. Encode non-string values as JSON.",
        Value::Object(schema)
    );
    Some(match description {
        Some(text) => format!("{text}\n\n{note}"),
        None => note,
    })
}

#[cfg(test)]
mod tests {
    use std::collections::BTreeMap;

    use rstest::rstest;
    use serde_json::{Value, json};

    use super::{Arguments, PromptArgument, describe};
    use crate::{Json, ProtocolError, protocol::JsonObject};

    fn read<T: PromptArgument + std::fmt::Debug>(value: Option<&Value>) -> String {
        format!("{:?}", T::from_argument(value))
    }

    #[rstest]
    #[case::string(read::<String>(Some(&json!("hi"))), r#"Ok("hi")"#)]
    #[case::string_from_a_number(read::<String>(Some(&json!(5))), r#"Ok("5")"#)]
    #[case::string_missing(read::<String>(None), r#"Err("is required")"#)]
    #[case::bool(read::<bool>(Some(&json!("true"))), "Ok(true)")]
    #[case::i8(read::<i8>(Some(&json!("-8"))), "Ok(-8)")]
    #[case::i16(read::<i16>(Some(&json!("16"))), "Ok(16)")]
    #[case::i32(read::<i32>(Some(&json!("32"))), "Ok(32)")]
    #[case::i64(read::<i64>(Some(&json!(64))), "Ok(64)")]
    #[case::i128(read::<i128>(Some(&json!("128"))), "Ok(128)")]
    #[case::isize(read::<isize>(Some(&json!("1"))), "Ok(1)")]
    #[case::u8(read::<u8>(Some(&json!("8"))), "Ok(8)")]
    #[case::u16(read::<u16>(Some(&json!("16"))), "Ok(16)")]
    #[case::u32(read::<u32>(Some(&json!("32"))), "Ok(32)")]
    #[case::u64(read::<u64>(Some(&json!("64"))), "Ok(64)")]
    #[case::u128(read::<u128>(Some(&json!("128"))), "Ok(128)")]
    #[case::usize(read::<usize>(Some(&json!("1"))), "Ok(1)")]
    #[case::f32(read::<f32>(Some(&json!("1.5"))), "Ok(1.5)")]
    #[case::f64(read::<f64>(Some(&json!("2.5"))), "Ok(2.5)")]
    #[case::not_a_number(read::<i64>(Some(&json!("ten"))), r#"Err("must be an integer, not \"ten\"")"#)]
    #[case::out_of_range(read::<u8>(Some(&json!("300"))), r#"Err("must be an integer from 0 to 255, not \"300\"")"#)]
    #[case::not_a_bool(read::<bool>(Some(&json!("yes"))), r#"Err("must be true or false, not \"yes\"")"#)]
    #[case::number_missing(read::<i64>(None), r#"Err("is required")"#)]
    #[case::optional_present(read::<Option<i64>>(Some(&json!("3"))), "Ok(Some(3))")]
    #[case::optional_missing(read::<Option<i64>>(None), "Ok(None)")]
    #[case::json(read::<Json<Vec<i64>>>(Some(&json!("[1, 2]"))), "Ok(Json([1, 2]))")]
    #[case::json_from_a_value(read::<Json<Vec<i64>>>(Some(&json!([3]))), "Ok(Json([3]))")]
    #[case::json_invalid(read::<Json<Vec<i64>>>(Some(&json!("[1,"))), r#"Err("must be JSON that matches the schema in its description, not \"[1,\"")"#)]
    #[case::json_missing(read::<Json<Vec<i64>>>(None), r#"Err("is required")"#)]
    fn arguments_are_read_from_strings(#[case] read: String, #[case] expected: &str) {
        assert_eq!(read, expected);
    }

    #[rstest]
    #[case::string(String::schema(), None)]
    #[case::bool(bool::schema(), Some(json!({ "type": "boolean" })))]
    #[case::i8(i8::schema(), Some(json!({ "type": "integer", "format": "int8", "minimum": -128, "maximum": 127 })))]
    #[case::i16(i16::schema(), Some(json!({ "type": "integer", "format": "int16", "minimum": -32768, "maximum": 32767 })))]
    #[case::i32(i32::schema(), Some(json!({ "type": "integer", "format": "int32" })))]
    #[case::i64(i64::schema(), Some(json!({ "type": "integer", "format": "int64" })))]
    #[case::i128(i128::schema(), Some(json!({ "type": "integer", "format": "int128" })))]
    #[case::isize(isize::schema(), Some(json!({ "type": "integer", "format": "int" })))]
    #[case::u8(u8::schema(), Some(json!({ "type": "integer", "format": "uint8", "minimum": 0, "maximum": 255 })))]
    #[case::u16(u16::schema(), Some(json!({ "type": "integer", "format": "uint16", "minimum": 0, "maximum": 65535 })))]
    #[case::u32(u32::schema(), Some(json!({ "type": "integer", "format": "uint32", "minimum": 0 })))]
    #[case::u64(u64::schema(), Some(json!({ "type": "integer", "format": "uint64", "minimum": 0 })))]
    #[case::u128(u128::schema(), Some(json!({ "type": "integer", "format": "uint128", "minimum": 0 })))]
    #[case::usize(usize::schema(), Some(json!({ "type": "integer", "format": "uint", "minimum": 0 })))]
    #[case::f32(f32::schema(), Some(json!({ "type": "number", "format": "float" })))]
    #[case::f64(f64::schema(), Some(json!({ "type": "number", "format": "double" })))]
    #[case::optional(Option::<bool>::schema(), Some(json!({ "type": "boolean" })))]
    #[case::json(Json::<BTreeMap<String, bool>>::schema(), Some(json!({ "type": "object", "additionalProperties": { "type": "boolean" } })))]
    fn typed_arguments_have_a_schema(
        #[case] schema: Option<JsonObject>,
        #[case] expected: Option<Value>,
    ) {
        assert_eq!(schema.map(Value::Object), expected);
    }

    #[rstest]
    #[case::text(String::required(), true)]
    #[case::number(i64::required(), true)]
    #[case::optional(Option::<String>::required(), false)]
    fn only_optional_arguments_are_not_required(#[case] required: bool, #[case] expected: bool) {
        assert_eq!(required, expected);
    }

    #[test]
    fn get_names_the_argument_in_its_error() {
        let arguments = Arguments::new(Some(JsonObject::new()));

        let error = arguments.get::<String>("code").unwrap_err();

        assert_eq!(
            error.to_string(),
            ProtocolError::invalid_params(r#"invalid arguments: "code" is required"#).to_string()
        );
    }

    #[test]
    fn get_reads_a_present_argument() {
        let arguments = Arguments::new(json!({ "n": "4" }).as_object().cloned());

        assert_eq!(arguments.get::<u8>("n").ok(), Some(4));
    }

    const NOTE: &str = r#"Provide a value matching the following JSON schema: {"type":"integer"}. Encode non-string values as JSON."#;

    #[rstest]
    #[case::text_with_docs(Some("The code."), None, Some("The code.".to_owned()))]
    #[case::text_without_docs(None, None, None)]
    #[case::typed_with_docs(Some("A count."), Some(json!({ "type": "integer" })), Some(format!("A count.\n\n{NOTE}")))]
    #[case::typed_without_docs(None, Some(json!({ "type": "integer" })), Some(NOTE.to_owned()))]
    fn descriptions_name_the_schema_of_typed_arguments(
        #[case] description: Option<&str>,
        #[case] schema: Option<Value>,
        #[case] expected: Option<String>,
    ) {
        let schema = schema.and_then(|s| s.as_object().cloned());

        assert_eq!(describe(description, schema), expected);
    }
}
