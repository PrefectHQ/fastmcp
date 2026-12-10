//! What a prompt handler returns: messages for the model.

use super::PromptError;
use crate::protocol::{self, ContentBlock, JsonObject, MetaObject, PromptMessage, Role};

/// One message of a rendered prompt.
#[derive(Clone, Debug, PartialEq)]
pub struct Message(PromptMessage);

impl Message {
    /// A message with this role and content.
    pub fn new(role: Role, content: ContentBlock) -> Self {
        Self(PromptMessage::new(role, content))
    }

    /// A text message from the user.
    pub fn user(text: impl Into<String>) -> Self {
        Self::new(Role::User, ContentBlock::text(text))
    }

    /// A text message from the assistant.
    pub fn assistant(text: impl Into<String>) -> Self {
        Self::new(Role::Assistant, ContentBlock::text(text))
    }
}

/// A rendered prompt: its messages, with an optional description and
/// `_meta`.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct PromptResult {
    messages: Vec<Message>,
    description: Option<String>,
    meta: Option<JsonObject>,
}

impl PromptResult {
    /// A result with these messages.
    pub fn new(messages: impl IntoIterator<Item = Message>) -> Self {
        Self {
            messages: messages.into_iter().collect(),
            ..Self::default()
        }
    }

    /// The description sent with the messages.  Without one, the prompt's
    /// own description is sent.
    #[must_use]
    pub fn description(mut self, text: impl Into<String>) -> Self {
        self.description = Some(text.into());
        self
    }

    /// The result's `_meta`.
    #[must_use]
    pub fn meta(mut self, meta: JsonObject) -> Self {
        self.meta = Some(meta);
        self
    }

    pub(crate) fn into_protocol(self, description: Option<&str>) -> protocol::GetPromptResult {
        let mut result =
            protocol::GetPromptResult::new(self.messages.into_iter().map(|m| m.0).collect());
        result.description = self.description.or(description.map(str::to_owned));
        result.meta = self.meta.map(MetaObject);
        result
    }
}

/// A value a prompt handler can return.
#[diagnostic::on_unimplemented(
    message = "`{Self}` cannot be returned from a prompt",
    note = "return String, Message, Vec<Message>, PromptResult, or a Result of one of them"
)]
pub trait IntoPromptResult {
    /// Converts the value into the prompt's result.
    ///
    /// # Errors
    ///
    /// Returns the error of a `Result` value.
    fn into_prompt_result(self) -> Result<PromptResult, PromptError>;
}

impl IntoPromptResult for PromptResult {
    fn into_prompt_result(self) -> Result<PromptResult, PromptError> {
        Ok(self)
    }
}

impl IntoPromptResult for Vec<Message> {
    fn into_prompt_result(self) -> Result<PromptResult, PromptError> {
        Ok(PromptResult::new(self))
    }
}

impl IntoPromptResult for Message {
    fn into_prompt_result(self) -> Result<PromptResult, PromptError> {
        Ok(PromptResult::new([self]))
    }
}

/// Text becomes one message from the user.
impl IntoPromptResult for String {
    fn into_prompt_result(self) -> Result<PromptResult, PromptError> {
        Message::user(self).into_prompt_result()
    }
}

/// Text becomes one message from the user.
impl IntoPromptResult for &'static str {
    fn into_prompt_result(self) -> Result<PromptResult, PromptError> {
        Message::user(self).into_prompt_result()
    }
}

impl<T: IntoPromptResult, E: Into<PromptError>> IntoPromptResult for Result<T, E> {
    fn into_prompt_result(self) -> Result<PromptResult, PromptError> {
        self.map_err(Into::into)?.into_prompt_result()
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::{Value, json};

    use super::{IntoPromptResult, Message, PromptResult};
    use crate::{
        ProtocolError,
        prompts::PromptError,
        protocol::{ContentBlock, Role},
    };

    fn wire(value: impl IntoPromptResult) -> Value {
        let result = value.into_prompt_result().unwrap();
        serde_json::to_value(result.into_protocol(Some("from the prompt"))).unwrap()
    }

    fn user(text: &str) -> Value {
        json!({
            "resultType": "complete",
            "description": "from the prompt",
            "messages": [{ "role": "user", "content": { "type": "text", "text": text } }],
        })
    }

    #[rstest]
    #[case::string(wire("hi".to_owned()), user("hi"))]
    #[case::str(wire("hi"), user("hi"))]
    #[case::message(wire(Message::user("hi")), user("hi"))]
    #[case::messages(wire(vec![Message::user("hi")]), user("hi"))]
    #[case::ok(wire(Ok::<_, PromptError>("hi")), user("hi"))]
    #[case::full(
        wire(PromptResult::new([Message::assistant("hello"), Message::new(Role::User, ContentBlock::text("hi"))])
            .description("mine")
            .meta(json!({ "k": 1 }).as_object().cloned().unwrap())),
        json!({
            "resultType": "complete",
            "description": "mine",
            "messages": [
                { "role": "assistant", "content": { "type": "text", "text": "hello" } },
                { "role": "user", "content": { "type": "text", "text": "hi" } },
            ],
            "_meta": { "k": 1 },
        })
    )]
    fn returns_become_messages(#[case] wire: Value, #[case] expected: Value) {
        assert_eq!(wire, expected);
    }

    #[test]
    fn an_error_result_is_the_error() {
        let result: Result<String, ProtocolError> = Err(ProtocolError::not_found("x"));

        let error = result.into_prompt_result().unwrap_err();

        assert_eq!(error.to_string(), "x (-32002)");
    }

    #[test]
    fn a_prompt_without_a_description_sends_none() {
        let result = PromptResult::new([]).into_protocol(None);

        assert_eq!(result.description, None);
    }
}
