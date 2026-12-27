//! [`Context::elicit`] and the state a handler keeps between rounds.

use schemars::JsonSchema;
use serde::{Deserialize, Serialize, de::DeserializeOwned};
use serde_json::{Map, Value};
use url::Url;

use super::{
    InputRequired,
    choice::{Choice, ChoiceError, choice_form},
    form::form_schema,
    round, validate,
};
use crate::{
    Context,
    context::RequestKind,
    protocol::{
        ElicitRequest, ElicitRequestParams, ElicitResult, ElicitationAction, ElicitationSchema,
        InputRequest,
    },
    tools::ToolError,
};

/// What `elicit` returns where a round cannot end with a request for input.
const NOT_AVAILABLE: &str = "elicitation is only available in tools, resources, and prompts";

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

impl<T> Elicitation<T> {
    /// The same answer with `Accept`'s value converted by `convert`.
    pub fn map<U>(self, convert: impl FnOnce(T) -> U) -> Elicitation<U> {
        match self {
            Self::Accept(value) => Elicitation::Accept(convert(value)),
            Self::Decline => Elicitation::Decline,
            Self::Cancel => Elicitation::Cancel,
        }
    }
}

impl Context {
    /// Asks the client to fill in a form whose fields are those of `T`.
    /// `key` names the question within this call, so each question a
    /// handler asks needs its own key, and `message` is shown to the user.
    ///
    /// The first time a handler reaches `elicit` for a key, `elicit` returns
    /// an error that the handler returns as it is, with `?`; the round ends
    /// with a request for input.  The client answers and calls again, the
    /// handler runs from the top, and `elicit` returns the answer.  Values
    /// stored with [`Context::set_request_state`] carry over to that run.
    /// Tools, resources, and prompts can all ask.
    ///
    /// `T` must be a struct whose fields are strings, numbers, booleans,
    /// enums of strings, or lists of enums of strings, because a form
    /// allows nothing else.  What schemars writes for a field shapes the
    /// form: `#[schemars(length(min = 3, max = 80))]` on a string,
    /// `#[schemars(range(min = 1, max = 5))]` on a number,
    /// `#[schemars(email)]`, `#[schemars(url)]` or
    /// `#[schemars(extend("format" = "date"))]` for a format,
    /// `#[schemars(title = "...")]` on an enum's variants for the names
    /// the user sees, and `#[schemars(length(min = 1))]` on a list for the
    /// number of items.  A field of any other type, a format other than
    /// `email`, `uri`, `date`, and `date-time`, and a minimum above a
    /// maximum fail the call with an unexpected tool error that names the
    /// field, because a client rejects such a form.
    ///
    /// The answer is checked against the form before the handler sees it:
    /// a field outside its choices, a string of the wrong length, or a
    /// number outside its range is a tool error that says what was wrong.
    ///
    /// # Errors
    ///
    /// Returns the error that ends the round when the client has not
    /// answered yet; when the client did not declare the elicitation
    /// capability, that error fails the call with JSON-RPC error -32021
    /// instead.  Returns a tool error when the answer does not match `T`,
    /// when `T` is not a form, and when the handler is not that of a tool,
    /// a resource, or a prompt.
    pub fn elicit<T: DeserializeOwned + JsonSchema>(
        &self,
        key: &str,
        message: impl Into<String>,
    ) -> Result<Elicitation<T>, ToolError> {
        self.ask_form(key, message.into(), form_schema::<T>()?)
    }

    /// Asks the client for one value, in a form with one field named
    /// `value`.  `V` is any type that is a form field, such as `bool` for a
    /// confirmation, `String`, `i64`, `f64`, an enum of strings, or a
    /// `Vec` of one.  It works as [`Context::elicit`] does.
    ///
    /// # Errors
    ///
    /// The errors of [`Context::elicit`].
    pub fn elicit_value<V: DeserializeOwned + JsonSchema>(
        &self,
        key: &str,
        message: impl Into<String>,
    ) -> Result<Elicitation<V>, ToolError> {
        let answer = self.elicit::<Single<V>>(key, message)?;
        Ok(answer.map(|single| single.value))
    }

    /// Asks the client to pick exactly one of `choices`, and returns the
    /// value of the one picked.  The form's field is a titled enum, so the
    /// user sees each choice's title.  The list can be built at run time.
    ///
    /// # Errors
    ///
    /// The errors of [`Context::elicit`], and a tool error when `choices`
    /// is empty, has an empty value, or repeats a value.
    pub fn elicit_choice(
        &self,
        key: &str,
        message: impl Into<String>,
        choices: impl IntoIterator<Item = Choice>,
    ) -> Result<Elicitation<String>, ToolError> {
        let choices: Vec<Choice> = choices.into_iter().collect();
        let schema = choice_form(false, &choices).map_err(|error| refused(&error))?;
        let answer = self.ask_form::<Single<String>>(key, message.into(), schema)?;
        Ok(answer.map(|single| single.value))
    }

    /// Asks the client to pick any number of `choices`, including none, and
    /// returns the value of each one picked.  The form's field is a list of
    /// titled enum items.
    ///
    /// # Errors
    ///
    /// The errors of [`Context::elicit_choice`].
    pub fn elicit_choices(
        &self,
        key: &str,
        message: impl Into<String>,
        choices: impl IntoIterator<Item = Choice>,
    ) -> Result<Elicitation<Vec<String>>, ToolError> {
        let choices: Vec<Choice> = choices.into_iter().collect();
        let schema = choice_form(true, &choices).map_err(|error| refused(&error))?;
        let answer = self.ask_form::<Single<Vec<String>>>(key, message.into(), schema)?;
        Ok(answer.map(|single| single.value))
    }

    /// Asks the client to send the user to `url`, for something a form
    /// cannot carry, such as signing in with a third party or entering a
    /// payment.  What the user enters goes to that page and never through
    /// the client or the model.  `message` tells the user why.
    ///
    /// `Elicitation::Accept` means the user agreed to open the URL, which
    /// says nothing about whether they finished what the page asks.  The
    /// client must have declared URL-mode elicitation, or the call fails
    /// with JSON-RPC error -32021.
    ///
    /// # Errors
    ///
    /// The errors of [`Context::elicit`], and a tool error when `url` is
    /// not an absolute `http` or `https` URL, or carries a user name or
    /// password.
    pub fn elicit_url(
        &self,
        key: &str,
        message: impl Into<String>,
        url: impl Into<String>,
    ) -> Result<Elicitation<()>, ToolError> {
        let Some(answer) = self.elicitation_answer(key)? else {
            let url = url.into();
            check_url(&url).map_err(ToolError::new)?;
            let params = ElicitRequestParams::UrlElicitationParams {
                meta: None,
                message: message.into(),
                url,
                elicitation_id: String::new(),
            };
            return Err(request(key, params));
        };
        resolve(&answer.action, || Ok(()))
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

    /// Asks for a form with `schema`, and reads the answer as `T`.
    fn ask_form<T: DeserializeOwned>(
        &self,
        key: &str,
        message: String,
        schema: ElicitationSchema,
    ) -> Result<Elicitation<T>, ToolError> {
        let Some(answer) = self.elicitation_answer(key)? else {
            let params = ElicitRequestParams::FormElicitationParams {
                meta: None,
                message,
                requested_schema: schema,
            };
            return Err(request(key, params));
        };
        resolve(&answer.action, || accepted(&schema, answer.content))
    }

    /// The client's verified answer to the question `key`, if it has
    /// answered.
    fn elicitation_answer(&self, key: &str) -> Result<Option<ElicitResult>, ToolError> {
        if !matches!(
            self.kind(),
            RequestKind::CallTool | RequestKind::GetPrompt | RequestKind::ReadResource
        ) {
            return Err(ToolError::new(NOT_AVAILABLE));
        }
        let Some(answer) = round(self).read(key) else {
            return Ok(None);
        };
        Ok(Some(serde_json::from_value(answer).map_err(mismatched)?))
    }
}

#[expect(
    clippy::needless_pass_by_value,
    reason = "map_err passes the error by value"
)]
fn mismatched(error: serde_json::Error) -> ToolError {
    ToolError::invalid_answer(format!(
        "the client's answer does not match the form: {error}"
    ))
}

/// The error that ends the round by asking the client `key`.
fn request(key: &str, params: ElicitRequestParams) -> ToolError {
    let request = InputRequest::Elicitation(ElicitRequest::new(params));
    ToolError::input_required(InputRequired::new([(key.to_owned(), request)]))
}

/// What the client's action means: the value `accept` reads from a form
/// the user submitted, or the end of the question.
fn resolve<T>(
    action: &ElicitationAction,
    accept: impl FnOnce() -> Result<T, ToolError>,
) -> Result<Elicitation<T>, ToolError> {
    Ok(match action {
        ElicitationAction::Accept => Elicitation::Accept(accept()?),
        ElicitationAction::Decline => Elicitation::Decline,
        // Cancel, and any action a later protocol adds, ends the question
        // without an answer.
        _ => Elicitation::Cancel,
    })
}

/// The form a client accepted, as `T`, after checking it against `schema`.
/// An accepted answer with no content is an empty form.
fn accepted<T: DeserializeOwned>(
    schema: &ElicitationSchema,
    content: Option<Value>,
) -> Result<T, ToolError> {
    let content = content.unwrap_or(Value::Object(Map::new()));
    let form = serde_json::to_value(schema).unwrap_or_default();
    validate::check(&form, &content).map_err(|problem| rejected(&problem))?;
    serde_json::from_value(content).map_err(mismatched)
}

/// A form with one field, for the questions that ask for one value.
#[derive(Deserialize, JsonSchema)]
struct Single<V> {
    value: V,
}

fn refused(error: &ChoiceError) -> ToolError {
    ToolError::new(error.to_string())
}

fn rejected(problem: &str) -> ToolError {
    ToolError::invalid_answer(format!("the client's answer breaks the form: {problem}"))
}

/// An error when `url` is not one that a person should be sent to: an
/// absolute `http` or `https` URL that parses, with a host and without
/// credentials.  The protocol forbids credentials in the URL of an
/// elicitation, and a scheme such as `javascript:` or `file:` is not a page
/// to send a user to.  The text is sent as it is, so it also has no
/// whitespace, control character, or backslash: a URL parser drops or
/// rewrites those, and a client that reads the text another way would go to
/// a different host than the parser here saw.
fn check_url(url: &str) -> Result<(), String> {
    let parsed = Url::parse(url).ok().filter(|parsed| {
        let web = matches!(parsed.scheme(), "http" | "https");
        let plain = !url
            .chars()
            .any(|c| c.is_whitespace() || c.is_control() || c == '\\');
        // A parser skips extra slashes after the scheme, so `https:///a`
        // would name host `a`.
        let one_authority = url
            .split_once("://")
            .is_some_and(|(_, rest)| !rest.starts_with('/'));
        web && plain
            && one_authority
            && parsed.host_str().is_some()
            && parsed.username().is_empty()
            && parsed.password().is_none()
    });
    parsed.map(|_| ()).ok_or_else(|| {
        format!("elicit_url needs an absolute http or https URL without credentials, not {url:?}")
    })
}

#[cfg(test)]
mod tests {
    use super::{check_url, mismatched, rejected};

    #[test]
    fn a_broken_answer_is_reported_with_the_reason() {
        let error = serde_json::from_str::<bool>("1").unwrap_err();

        assert_eq!(
            (rejected("is too long").to_string(), mismatched(error).to_string()),
            (
                "the client's answer breaks the form: is too long".to_owned(),
                "the client's answer does not match the form: invalid type: integer `1`, expected a boolean at line 1 column 1".to_owned()
            )
        );
    }

    #[test]
    fn a_url_without_a_scheme_is_refused_with_the_url() {
        assert_eq!(
            check_url("example.com"),
            Err("elicit_url needs an absolute http or https URL without credentials, not \"example.com\"".to_owned())
        );
    }

    #[test]
    fn a_web_url_with_a_host_is_accepted() {
        assert_eq!(check_url("https://example.com/a?b=c"), Ok(()));
    }

    #[test]
    fn a_url_with_a_space_is_refused() {
        assert!(check_url("https://example.com/a b").is_err());
    }
}
