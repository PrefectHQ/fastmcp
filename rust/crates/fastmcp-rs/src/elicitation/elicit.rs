//! [`Context::elicit`] and the state a handler keeps between rounds.

use schemars::JsonSchema;
use serde::{Serialize, de::DeserializeOwned};
use serde_json::{Map, Value};

use super::{InputRequired, round};
use crate::{
    Context,
    context::RequestKind,
    protocol::{
        ElicitRequest, ElicitRequestParams, ElicitResult, ElicitationAction, ElicitationSchema,
        InputRequest,
    },
    tools::ToolError,
};

/// What `elicit` returns outside a tool.
const TOOLS_ONLY: &str = "elicitation is only available in tools";

/// What `elicit` returns when the client cannot answer.
const NO_CAPABILITY: &str =
    "the client did not declare the elicitation capability, so the tool cannot ask it for input";

/// The client's answer to [`Context::elicit`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Elicitation<T> {
    /// The user submitted the form.
    Accept(T),
    /// The user refused to answer.
    Decline,
    /// The user dismissed the form without choosing.
    Cancel,
}

impl Context {
    /// Asks the client to fill in a form whose fields are those of `T`.
    /// `key` names the question within this tool, so each question a
    /// handler asks needs its own key, and `message` is shown to the user.
    ///
    /// The first time a handler reaches `elicit` for a key, `elicit` returns
    /// an error that the handler returns as it is, with `?`; the round ends
    /// with a request for input.  The client answers and calls the tool
    /// again, the handler runs from the top, and `elicit` returns the
    /// answer.  Values stored with [`Context::set_request_state`] carry over
    /// to that run.
    ///
    /// `T` must be a struct whose fields are strings, numbers, booleans, or
    /// enums of strings, because a form allows nothing else.
    ///
    /// # Errors
    ///
    /// Returns the error that ends the round when the client has not
    /// answered yet.  Returns a tool error when the client did not declare
    /// the elicitation capability, when the answer does not match `T`, when
    /// `T` is not a form, and when the handler is not a tool's.
    pub fn elicit<T: DeserializeOwned + JsonSchema>(
        &self,
        key: &str,
        message: impl Into<String>,
    ) -> Result<Elicitation<T>, ToolError> {
        let Some(answer) = self.elicitation_answer(key)? else {
            return Err(self.request_input(
                key,
                message.into(),
                ElicitationSchema::from_type::<T>()?,
            ));
        };
        Ok(match answer.action {
            ElicitationAction::Accept => Elicitation::Accept(accepted(answer.content)?),
            ElicitationAction::Decline => Elicitation::Decline,
            // Cancel, and any action a later protocol adds, ends the
            // question without an answer.
            _ => Elicitation::Cancel,
        })
    }

    /// Stores a value that [`Context::request_state`] returns on the next
    /// round of this tool call.  The value goes to the client sealed in the
    /// request state when the round ends with a request for input; when the
    /// round ends any other way, it is dropped.
    ///
    /// The client can read the value, because sealing signs it and does not
    /// encrypt it, so it must not hold secrets.
    ///
    /// # Errors
    ///
    /// Returns an unexpected tool error when `value` does not serialize to
    /// JSON.
    pub fn set_request_state<T: Serialize>(&self, value: &T) -> Result<(), ToolError> {
        let value = serde_json::to_value(value)?;
        round(self).state = Some(value);
        Ok(())
    }

    /// The value stored with [`Context::set_request_state`] in this round or
    /// an earlier one, or `None` when there is none or it does not
    /// deserialize as `T`.
    pub fn request_state<T: DeserializeOwned>(&self) -> Option<T> {
        let state = round(self).state.clone()?;
        serde_json::from_value(state).ok()
    }

    /// The client's verified answer to the question `key`, if it has
    /// answered.
    fn elicitation_answer(&self, key: &str) -> Result<Option<ElicitResult>, ToolError> {
        if self.kind() != RequestKind::Tool {
            return Err(ToolError::new(TOOLS_ONLY));
        }
        let Some(answer) = round(self).answers.get(key).cloned() else {
            return Ok(None);
        };
        Ok(Some(serde_json::from_value(answer).map_err(mismatched)?))
    }

    /// The error that ends the round by asking the client `key`.
    fn request_input(&self, key: &str, message: String, schema: ElicitationSchema) -> ToolError {
        let capabilities = self.client_capabilities().unwrap_or_default();
        if capabilities.elicitation.is_none() {
            return ToolError::new(NO_CAPABILITY);
        }
        let params = ElicitRequestParams::FormElicitationParams {
            meta: None,
            message,
            requested_schema: schema,
        };
        let request = InputRequest::Elicitation(ElicitRequest::new(params));
        ToolError::input_required(InputRequired {
            requests: [(key.to_owned(), request)].into(),
        })
    }
}

/// The form a client accepted, as `T`.  An accepted answer with no content
/// is an empty form.
fn accepted<T: DeserializeOwned>(content: Option<Value>) -> Result<T, ToolError> {
    let content = content.unwrap_or(Value::Object(Map::new()));
    serde_json::from_value(content).map_err(mismatched)
}

#[expect(
    clippy::needless_pass_by_value,
    reason = "map_err passes the error by value"
)]
fn mismatched(error: serde_json::Error) -> ToolError {
    ToolError::new(format!(
        "the client's answer does not match the form: {error}"
    ))
}
