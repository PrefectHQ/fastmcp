//! The request methods an extension serves.

use std::{fmt, sync::Arc};

use futures::{FutureExt, future::BoxFuture};
use serde::{Serialize, de::DeserializeOwned};
use serde_json::Value;

use crate::{Context, ProtocolError};

/// Methods of the protocol that rmcp parses into typed requests and that
/// fastmcp answers itself, so an extension that names one never sees it.
/// The typed requests that do reach extensions, `tasks/*`, `skills/*`, and
/// `resources/directory/read`, are not here.
pub(crate) const PROTOCOL_METHODS: &[&str] = &[
    "initialize",
    "server/discover",
    "ping",
    "completion/complete",
    "logging/setLevel",
    "prompts/get",
    "prompts/list",
    "resources/list",
    "resources/templates/list",
    "resources/read",
    "resources/subscribe",
    "resources/unsubscribe",
    "subscriptions/listen",
    "tools/call",
    "tools/list",
];

type Handler =
    Arc<dyn Fn(Context, Value) -> BoxFuture<'static, Result<Value, ProtocolError>> + Send + Sync>;

/// A request method that an extension serves: its name, such as
/// `events/list`, and its handler.
#[derive(Clone)]
pub struct Method {
    name: String,
    handler: Handler,
}

impl Method {
    /// A method named `name` that calls `handler` with the request's
    /// [`Context`] and its `params` deserialized as `P`, and answers with
    /// the handler's result serialized as JSON.  A request with no `params`
    /// reads as an empty object.  Params that do not deserialize as `P` get
    /// an invalid-params error (-32602).  The server answers a panic in the
    /// handler with an internal error (-32603), as it does for any request.
    pub fn new<P, R, F, Fut>(name: impl Into<String>, handler: F) -> Method
    where
        P: DeserializeOwned + Send + 'static,
        R: Serialize,
        F: Fn(Context, P) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = Result<R, ProtocolError>> + Send + 'static,
    {
        let handler = Arc::new(handler);
        let handler: Handler = Arc::new(move |ctx, params| {
            let handler = Arc::clone(&handler);
            let call = async move {
                let params = serde_json::from_value(params).map_err(|e| invalid_params(&e))?;
                let result = handler(ctx, params).await?;
                serde_json::to_value(result).map_err(|e| unserializable(&e))
            };
            call.boxed()
        });
        Method {
            name: name.into(),
            handler,
        }
    }

    /// The method's name.
    pub fn name(&self) -> &str {
        &self.name
    }

    pub(crate) fn call(
        &self,
        ctx: Context,
        params: Option<Value>,
    ) -> BoxFuture<'static, Result<Value, ProtocolError>> {
        let params = params.unwrap_or(Value::Object(serde_json::Map::new()));
        (self.handler)(ctx, params)
    }
}

impl fmt::Debug for Method {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Method")
            .field("name", &self.name)
            .finish_non_exhaustive()
    }
}

fn invalid_params(error: &serde_json::Error) -> ProtocolError {
    ProtocolError::invalid_params(format!("invalid params: {error}"))
}

fn unserializable(error: &serde_json::Error) -> ProtocolError {
    ProtocolError::internal(format!("the result could not be serialized: {error}"))
}

/// What is wrong with an extension's `methods`, when one is a protocol
/// method fastmcp answers or one that `served` already holds.  Adds the
/// methods to `served`.
pub(super) fn problem(
    methods: impl IntoIterator<Item = String>,
    served: &mut Vec<String>,
) -> Option<String> {
    for method in methods {
        if PROTOCOL_METHODS.contains(&method.as_str()) {
            return Some(format!(
                "{method} is a protocol method that fastmcp answers"
            ));
        }
        if served.contains(&method) {
            return Some(format!("another extension serves {method}"));
        }
        served.push(method);
    }
    None
}
