//! [`UsageMiddleware`].

use std::{
    fmt::Write as _,
    sync::Arc,
    time::{Duration, Instant},
};

use hmac::{Hmac, KeyInit, Mac};
use sha2::Sha256;

use crate::{
    AccessToken, Context,
    middleware::{InjectedCall, Middleware, Next, RequestError},
    protocol::{
        CallToolRequestParams, CallToolResponse, CallToolResult, GetPromptRequestParams,
        GetPromptResponse,
    },
};

/// How [`UsageMiddleware`] reports the authenticated user.
#[derive(Clone)]
pub enum UserId {
    /// A keyed SHA-256 digest of the user, so that usage can be grouped by
    /// user without exporting the identity.  It is the default for a
    /// reason: an unkeyed digest of a known identity, such as an email
    /// address, can be recomputed and matched.
    Hashed(Arc<[u8]>),
    /// The token's subject, or its client ID.
    Raw,
    /// No user.
    Omit,
}

impl std::fmt::Debug for UserId {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(match self {
            Self::Hashed(_) => "Hashed(<redacted>)",
            Self::Raw => "Raw",
            Self::Omit => "Omit",
        })
    }
}

impl UserId {
    /// Reports a digest keyed with `salt`.
    ///
    /// # Panics
    ///
    /// Panics when `salt` is empty, which would key nothing.
    pub fn hashed(salt: impl AsRef<[u8]>) -> Self {
        assert!(
            !salt.as_ref().is_empty(),
            "the salt of a hashed user ID must not be empty"
        );
        Self::Hashed(salt.as_ref().into())
    }

    /// The user to report for `token`, and whether it is hashed.
    fn report(&self, token: Option<&AccessToken>) -> Option<(String, bool)> {
        let token = token?;
        let identity = token
            .subject
            .as_deref()
            .filter(|subject| !subject.is_empty())
            .unwrap_or(&token.client_id);
        match self {
            _ if identity.is_empty() => None,
            Self::Omit => None,
            Self::Raw => Some((identity.to_owned(), false)),
            Self::Hashed(salt) => Some((digest(salt, identity), true)),
        }
    }
}

/// The first 32 hex characters of the HMAC-SHA256 of `identity`.
#[expect(clippy::expect_used, reason = "HMAC accepts a key of any length")]
fn digest(salt: &[u8], identity: &str) -> String {
    let mut mac = Hmac::<Sha256>::new_from_slice(salt).expect("HMAC accepts a key of any length");
    mac.update(identity.as_bytes());
    let bytes = mac.finalize().into_bytes();
    bytes.iter().take(16).fold(String::new(), |mut hex, byte| {
        let _ = write!(hex, "{byte:02x}");
        hex
    })
}

/// One tool call or prompt get, as a [`UsageRecorder`] receives it.  Its
/// fields are the facts Python `FastMCP` puts on the
/// `mcp.server.operation.duration` metric, with the names of the
/// OpenTelemetry MCP semantic conventions beside them.
#[derive(Clone, Debug, PartialEq, Eq)]
#[non_exhaustive]
pub struct Usage {
    /// `tools/call` or `prompts/get` (`mcp.method.name`).
    pub method: &'static str,
    /// The tool or prompt the client asked for (`gen_ai.tool.name` or
    /// `gen_ai.prompt.name`).  It is empty when the server has no such
    /// component, because the name is then whatever the client sent.
    pub name: String,
    /// From when the request reaches the middleware until the result
    /// returns to it.
    pub duration: Duration,
    /// Empty for a call that succeeded (`error.type`).  `tool_error` for a
    /// tool result with `isError` set or a tool that failed, `cancelled`
    /// for a request the client cancelled, and the JSON-RPC code as text
    /// for a protocol error, except the codes that the conventions treat as
    /// the client's mistake (-32700, -32600, -32601, -32602, -32002).
    pub error_type: String,
    /// The JSON-RPC error code as text, when the request failed with a
    /// protocol error (`rpc.status_code`).  It is set for the codes that
    /// `error_type` leaves empty.
    pub status_code: String,
    /// The authenticated user, or empty when there is none or the mode is
    /// [`UserId::Omit`].  With [`UserId::Hashed`] it is the first 32
    /// characters of the digest (`enduser.pseudo.id`); otherwise the
    /// identity itself (`enduser.id`).
    pub user: String,
    /// Whether `user` is a digest.
    pub user_hashed: bool,
}

/// Receives a [`Usage`] for every tool call and prompt get.  It is called
/// on the request's task when the operation returns or is cancelled, so it
/// should not block.
/// `fastmcp-sdk-otel` implements it with the `mcp.server.operation.duration`
/// histogram; the [`Context`] is there for the attributes that come from the
/// request, such as the protocol version and the server's name.
///
/// A closure of `Fn(&Context, &Usage)` is a recorder.
pub trait UsageRecorder: Send + Sync + 'static {
    /// Records one call or get.
    fn record(&self, ctx: &Context, usage: &Usage);
}

impl<F: Fn(&Context, &Usage) + Send + Sync + 'static> UsageRecorder for F {
    fn record(&self, ctx: &Context, usage: &Usage) {
        self(ctx, usage);
    }
}

/// Reports each tool call and prompt get to a [`UsageRecorder`], once, with
/// how long it took, whether it failed, and who called.  It is Python
/// `FastMCP`'s `UsageMiddleware`; Python records the same facts on an
/// OpenTelemetry histogram, and the recorder in `fastmcp-sdk-otel` does that
/// here.
///
/// The duration is as the middleware sees it, so add it before the
/// middleware that handle errors or answer without calling the rest of the
/// chain.  A failure is classified by what the client will receive: a
/// JSON-RPC error by its code, a failed tool as `tool_error`, and any other
/// failure of a prompt as the internal error (-32603).  A call that starts
/// a background task is measured at submission.
pub struct UsageMiddleware {
    recorder: Arc<dyn UsageRecorder>,
    user: UserId,
}

impl std::fmt::Debug for UsageMiddleware {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("UsageMiddleware")
            .field("user", &self.user)
            .finish_non_exhaustive()
    }
}

/// The JSON-RPC codes that the OpenTelemetry conventions say describe a
/// request the server could not serve, not a failure of the server.
const CLIENT_ERROR_CODES: [i32; 5] = [-32700, -32600, -32601, -32602, -32002];

/// A timeout can drop the operation while its future is suspended. The
/// measurement lives across that await so its duration is still recorded.
struct Measurement<'a> {
    ctx: &'a Context,
    recorder: &'a dyn UsageRecorder,
    began: Instant,
    usage: Usage,
    answered: bool,
}

impl Drop for Measurement<'_> {
    fn drop(&mut self) {
        // A recorder is application code and may itself panic.
        if std::thread::panicking() {
            return;
        }
        if !self.answered {
            "cancelled".clone_into(&mut self.usage.error_type);
        }
        self.usage.duration = self.began.elapsed();
        self.recorder.record(self.ctx, &self.usage);
    }
}

impl UsageMiddleware {
    /// A middleware that reports to `recorder`, with the user as `user`
    /// says.
    pub fn new(recorder: impl UsageRecorder, user: UserId) -> Self {
        Self {
            recorder: Arc::new(recorder),
            user,
        }
    }

    /// Runs `operation` and reports it.  `known` says whether the server
    /// has the component, for the name that is left out when it does not.
    async fn report<T>(
        &self,
        ctx: &Context,
        method: &'static str,
        name: &str,
        known: impl FnOnce() -> bool,
        failed_result: impl FnOnce(&T) -> bool,
        operation: impl Future<Output = Result<T, RequestError>>,
    ) -> Result<T, RequestError> {
        let began = Instant::now();
        let (user, user_hashed) = self
            .user
            .report(ctx.access_token().as_ref())
            .unwrap_or_default();
        let usage = Usage {
            method,
            name: name.to_owned(),
            duration: Duration::ZERO,
            error_type: String::new(),
            status_code: String::new(),
            user,
            user_hashed,
        };
        let mut measurement = Measurement {
            ctx,
            recorder: &*self.recorder,
            began,
            usage,
            answered: false,
        };
        let outcome = operation.await;
        measurement.answered = true;
        let usage = &mut measurement.usage;
        match &outcome {
            Ok(result) if failed_result(result) => "tool_error".clone_into(&mut usage.error_type),
            Ok(_) => {}
            Err(error) => {
                (usage.error_type, usage.status_code) = classify(ctx, method, error);
                if !known() {
                    usage.name.clear();
                }
            }
        }
        outcome
    }
}

/// The error type and status code of a request that failed with `error`,
/// as the client will receive it.
fn classify(ctx: &Context, method: &str, error: &RequestError) -> (String, String) {
    if ctx.is_cancelled() {
        return ("cancelled".to_owned(), String::new());
    }
    let code = match error.as_protocol() {
        Some(protocol) => protocol.code(),
        None if method == "tools/call" => return ("tool_error".to_owned(), String::new()),
        None => -32603,
    };
    let status = code.to_string();
    if CLIENT_ERROR_CODES.contains(&code) {
        (String::new(), status)
    } else {
        (status.clone(), status)
    }
}

fn is_error_result(response: &CallToolResponse) -> bool {
    matches!(
        response,
        CallToolResponse::Complete(CallToolResult {
            is_error: Some(true),
            ..
        })
    )
}

impl Middleware for UsageMiddleware {
    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        let name = params.name.to_string();
        self.report(
            &ctx,
            "tools/call",
            &name,
            || {
                // An injected tool is known although the registry lacks it.
                ctx.get::<InjectedCall>()
                    .is_some_and(|call| call.0.name() == name)
                    || ctx.server().get_tool(&name).is_some()
            },
            is_error_result,
            next.run(params, ctx.clone()),
        )
        .await
    }

    async fn on_get_prompt(
        &self,
        params: GetPromptRequestParams,
        ctx: Context,
        next: Next<GetPromptRequestParams, GetPromptResponse>,
    ) -> Result<GetPromptResponse, RequestError> {
        let name = params.name.clone();
        self.report(
            &ctx,
            "prompts/get",
            &name,
            || ctx.server().get_prompt(&name).is_some(),
            |_| false,
            next.run(params, ctx.clone()),
        )
        .await
    }
}
