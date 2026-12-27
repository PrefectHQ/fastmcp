//! Asking the client for input in the middle of a tool call, a resource
//! read, or a prompt.
//!
//! MCP 2026-07-28 has no session, so a handler cannot wait for an answer.
//! Instead [`Context::elicit`] ends the round with an input-required result,
//! the client answers and calls the tool again, and the handler runs from
//! the top.  On that run `elicit` returns the answer.  What the handler
//! stores with [`Context::set_request_state`] comes back on the next run
//! through [`Context::request_state`].

mod answer;
mod choice;
mod elicit;
mod form;
mod format;
#[cfg(test)]
pub(crate) mod raw;
pub(crate) mod state;
mod validate;

use std::{
    collections::{BTreeMap, BTreeSet},
    sync::{Arc, MutexGuard, PoisonError},
};

use base64::{Engine, engine::general_purpose::URL_SAFE_NO_PAD};
use serde_json::{Value, json};
use sha2::{Digest, Sha256};

pub use self::{
    answer::InputAnswer, choice::Choice, elicit::Elicitation, state::RequestStateKeyError,
};
use crate::{
    Context, ProtocolError,
    middleware::RequestError,
    protocol,
    tools::{ToolError, ToolResult, error::complete},
};

/// The answer a client gets when its `requestState` does not open: it was
/// tampered with, sealed for another call, or it expired.
const INVALID_STATE: &str = "Invalid or expired requestState";

/// The requests a handler is waiting on.
///
/// [`Context::elicit`] returns one inside a [`ToolError`] when it needs to ask
/// the client.  A handler returns that error as it is.  An `InputRequired`
/// with no requests ends the round with only the sealed state, and the
/// client calls again after a short wait.
///
/// A request that needs a client capability the client did not declare,
/// such as elicitation or sampling, fails the call with JSON-RPC error
/// -32021 instead, whose data names the capability.
#[derive(Debug, Default)]
pub struct InputRequired {
    requests: protocol::InputRequests,
}

impl InputRequired {
    /// Asks the client for each request, under its key.  The client answers
    /// and calls again, and the handler runs from the top.
    ///
    /// [`Context::elicit`] builds an elicitation request and reads its
    /// answer; this constructor is for requests it does not build, such as
    /// a sampling request.  [`Context::client_capabilities`] says which
    /// requests the client can answer.
    pub fn new(requests: impl IntoIterator<Item = (String, protocol::InputRequest)>) -> Self {
        Self {
            requests: requests.into_iter().collect(),
        }
    }
}

/// What the elicitation code tracks during one round of a request.
#[derive(Debug, Default)]
pub(crate) struct Round {
    /// The verified answers from this round and every earlier round.
    answers: protocol::InputResponses,
    /// The keys the handler has read in this round.  Only those answers go
    /// into the sealed state, so a client cannot make the server hand back
    /// what the handler never asked for.
    read: BTreeSet<String>,
    /// The value for [`Context::request_state`].
    state: Option<Value>,
}

impl Round {
    /// The answer to `key`, remembered as read so that the state keeps it.
    fn read(&mut self, key: &str) -> Option<Value> {
        let answer = self.answers.get(key).cloned();
        if answer.is_some() {
            self.read.insert(key.to_owned());
        }
        answer
    }
}

/// Runs a tool handler once, turning an input-required error into an
/// `InputRequiredResult` with a sealed `requestState`.  The handler's
/// failure stays an error, for the middleware to see.
pub(crate) async fn drive<F, Fut>(
    ctx: &Context,
    call: F,
) -> Result<protocol::CallToolResponse, RequestError>
where
    F: Fn(Context) -> Fut + Send + Sync,
    Fut: Future<Output = Result<ToolResult, ToolError>> + Send,
{
    begin_round(ctx)?;
    match complete(call(ctx.clone()).await) {
        Ok(response) => response,
        Err(request) => Ok(end_round(ctx, request)?.into()),
    }
}

/// Starts a round of a request that can ask for input: reads the answers
/// that came with the request and in its sealed state.  A prompt or a
/// resource calls it before its handler runs, as `drive` does for a tool.
pub(crate) fn begin_round(ctx: &Context) -> Result<(), ProtocolError> {
    *round(ctx) = begin(ctx)?;
    Ok(())
}

/// A proxy already has the encoded backend state. It stays opaque inside
/// the envelope the front server seals for this round.
#[cfg(feature = "proxy")]
pub(crate) fn set_backend_state(ctx: &Context, state: Option<String>) {
    round(ctx).state = state.map(Value::String);
}

/// Ends a round whose handler asked for input: the result that carries its
/// requests and the sealed state, or the missing-capability error when the
/// client cannot answer one of them.
pub(crate) fn end_round(
    ctx: &Context,
    request: InputRequired,
) -> Result<protocol::InputRequiredResult, ProtocolError> {
    declared(ctx, &request).map(|()| input_required(ctx, request))
}

/// An error when any of `request`'s requests needs a client capability that
/// the client did not declare, because the protocol forbids sending a
/// client a request it cannot answer.  The requests are in key order, so the
/// error names the same capability every time.
fn declared(ctx: &Context, request: &InputRequired) -> Result<(), ProtocolError> {
    let capabilities = ctx.client_capabilities();
    let mut needs = request.requests.values();
    let missing = needs.find_map(|request| missing(&capabilities, request));
    missing.map_or(Ok(()), |(name, required)| {
        missing_capability(name, &required)
    })
}

/// The capability `request` needs, when `capabilities` does not declare it:
/// its name for the error message, and the `requiredCapabilities` that the
/// error reports.
fn missing(
    capabilities: &protocol::ClientCapabilities,
    request: &protocol::InputRequest,
) -> Option<(&'static str, Value)> {
    match request {
        protocol::InputRequest::CreateMessage(_) => {
            let declared = capabilities.sampling.is_some();
            (!declared).then_some(("sampling", json!({ "sampling": {} })))
        }
        protocol::InputRequest::ListRoots(_) => {
            let declared = capabilities.roots.is_some();
            (!declared).then_some(("roots", json!({ "roots": {} })))
        }
        _ => missing_mode(capabilities.elicitation.as_ref(), request),
    }
}

/// The elicitation mode that `request` asks in, when the client did not
/// declare it.  A client that declares `elicitation` with neither `form`
/// nor `url` supports form mode only, as the spec treats an empty
/// `elicitation` object as form mode.
fn missing_mode(
    declared: Option<&protocol::ElicitationCapability>,
    request: &protocol::InputRequest,
) -> Option<(&'static str, Value)> {
    let url = matches!(
        request,
        protocol::InputRequest::Elicitation(elicit)
            if matches!(elicit.params, protocol::ElicitRequestParams::UrlElicitationParams { .. })
    );
    let (supported, name, mode) = match (url, declared) {
        (true, declared) => {
            let supported = declared.is_some_and(|declared| declared.url.is_some());
            (supported, "elicitation.url", json!({ "url": {} }))
        }
        (false, None) => (false, "elicitation", json!({})),
        (false, Some(declared)) => {
            let supported = declared.form.is_some() || declared.url.is_none();
            (supported, "elicitation.form", json!({ "form": {} }))
        }
    };
    (!supported).then_some((name, json!({ "elicitation": mode })))
}

/// The protocol's missing-capability error (-32021) for a client capability,
/// which `name` says in words and `required` gives as the
/// `requiredCapabilities` data.
fn missing_capability(name: &str, required: &Value) -> Result<(), ProtocolError> {
    let message = format!(
        "the request needs the client's {name} capability, which the client did not declare"
    );
    let data = json!({ "requiredCapabilities": required });
    let code = rmcp::model::ErrorCode::MISSING_REQUIRED_CLIENT_CAPABILITY;
    Err(rmcp::ErrorData::new(code, message, Some(data)).into())
}

/// When a background task received all the answers to a signed round.
/// A worker can [insert](Context::insert) this into its detached context
/// so queue delay does not count against the round's deadline. Both fields
/// must come from the server's task record, never from the client.
#[derive(Clone, Debug)]
pub struct TaskAnswer {
    /// The exact signed state of the answered round. Other calls sharing
    /// this context still check their own state against the current time.
    pub request_state: Arc<str>,
    /// When the server recorded the last answer, in Unix milliseconds.
    pub received_at_ms: u64,
}

/// The round a request starts: this request's responses, and the answers
/// and state from its sealed `requestState`.
///
/// A response is read whether or not the server asked for it, as SEP-2322
/// says a server should ignore what it does not recognize: a handler reads
/// only the keys it asks for, and a client that answers before it is asked
/// could as well answer when asked.  An answer sealed in an earlier round
/// wins over a response under the same key, so a retry cannot change an
/// answer the handler already acted on.
fn begin(ctx: &Context) -> Result<Round, ProtocolError> {
    let mut answers = ctx.raw_input_responses().cloned().unwrap_or_default();
    well_formed(&answers)?;
    let Some(sealed) = ctx.raw_request_state() else {
        return Ok(Round {
            answers,
            read: BTreeSet::new(),
            state: None,
        });
    };
    let received = ctx
        .get::<TaskAnswer>()
        .filter(|answer| answer.request_state.as_ref() == sealed)
        .map_or_else(state::now, |answer| answer.received_at_ms);
    let opened = ctx.codec().open(sealed, &binding(ctx), received);
    let envelope = opened.ok_or_else(invalid_state)?;
    answers.extend(envelope.answers);
    Ok(Round {
        answers,
        read: BTreeSet::new(),
        state: envelope.state,
    })
}

/// The most bytes of JSON that one request's `inputResponses` may total.
/// A form answer is small, and a sampling result is a model's reply, so the
/// limit leaves room for a long one while bounding what a client can make
/// the server parse.
const MAX_INPUT_RESPONSES_BYTES: usize = 256 * 1024;

/// An error when a response is not an object, as every kind of answer the
/// protocol allows is: an elicitation, sampling, or roots result, or when
/// the responses total more than [`MAX_INPUT_RESPONSES_BYTES`].
fn well_formed(responses: &protocol::InputResponses) -> Result<(), ProtocolError> {
    let size: usize = responses
        .values()
        .map(|value| value.to_string().len())
        .sum();
    if size > MAX_INPUT_RESPONSES_BYTES {
        let message =
            format!("the inputResponses are larger than {MAX_INPUT_RESPONSES_BYTES} bytes");
        return Err(ProtocolError::invalid_params(message));
    }
    let malformed = responses.iter().find(|(_, value)| !value.is_object());
    malformed.map_or(Ok(()), |(key, _)| {
        let message = format!("the input response {key} is not an object");
        Err(ProtocolError::invalid_params(message))
    })
}

fn invalid_state() -> ProtocolError {
    ProtocolError::invalid_params(INVALID_STATE)
}

/// The result that ends a round: the handler's requests, and a sealed state
/// that holds every answer so far and the handler's stored value.
fn input_required(ctx: &Context, request: InputRequired) -> protocol::InputRequiredResult {
    let ttl = u64::try_from(ctx.request_state_ttl().as_millis()).unwrap_or(u64::MAX);
    let round = round(ctx);
    let kept: BTreeMap<_, _> = round
        .answers
        .iter()
        .filter(|(key, _)| round.read.contains(*key))
        .collect();
    let envelope = json!({
        "expires": state::now().saturating_add(ttl),
        "answers": kept,
        "state": round.state,
    });
    let sealed = ctx.codec().seal(&envelope, &binding(ctx));
    let requests = (!request.requests.is_empty()).then_some(request.requests);
    protocol::InputRequiredResult::new(requests, Some(sealed))
}

/// The associated data a sealed state is bound to: the server, the method,
/// the tool, prompt, or resource, the arguments, and the principal.  State
/// sealed for one call does not open for another, or for another principal
/// who gets hold of it.
fn binding(ctx: &Context) -> Vec<u8> {
    let parts = [
        ctx.server_name(),
        ctx.method(),
        ctx.component(),
        ctx.arguments_digest(),
        &principal(ctx),
    ];
    let mut binding = parts.join("\n");
    if let Some(public) = &ctx.mounted_as {
        binding.push('\n');
        binding.push_str(public);
    }
    binding.into_bytes()
}

/// A digest of who the request is from: the token's client id, its issuer
/// when the token has an `iss` claim, and its subject.  A request with no
/// token, from stdio or an unauthenticated server, has no principal and
/// gets the empty string.  A subject is unique only per issuer, so the
/// digest covers all three.
fn principal(ctx: &Context) -> String {
    let Some(token) = ctx.access_token() else {
        return String::new();
    };
    let identity = json!([token.client_id, token.claims.get("iss"), token.subject]);
    let digest = Sha256::digest(identity.to_string());
    URL_SAFE_NO_PAD.encode(digest)
}

fn round(ctx: &Context) -> MutexGuard<'_, Round> {
    ctx.round().lock().unwrap_or_else(PoisonError::into_inner)
}

#[cfg(test)]
mod middleware;
#[cfg(test)]
mod other_requests;
#[cfg(all(test, feature = "http-server"))]
mod principal;
#[cfg(test)]
mod tests;
