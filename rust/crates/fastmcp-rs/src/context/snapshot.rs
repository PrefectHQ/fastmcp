//! A request captured so a background task can restore it.

use serde::{Deserialize, Serialize};

use super::{
    AccessToken, Context, Source, TransportKind,
    redact::{REDACTED, is_credential_header},
};
use crate::protocol;

/// What a detached [`Context`] knows about the request it was made from:
/// its id, method, `_meta`, HTTP headers, and access token.  Take one with
/// [`Context::snapshot`] while the request is live, store it as JSON, and
/// restore it with [`Context::detached`].
///
/// The snapshot carries every header, credentials included, and the
/// access token, because a detached handler must see what a live one sees.
/// Store it as carefully as a token.  Its `Debug` output replaces every
/// header whose name contains `auth`, `cookie`, `token`, `secret`,
/// `password`, `session`, `credential`, `api-key`, or `apikey`, and the
/// token; serializing it keeps them.
#[derive(Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
#[non_exhaustive]
pub struct RequestSnapshot {
    /// The JSON-RPC id of the request.
    pub request_id: protocol::RequestId,
    /// The request's method, such as `tools/call`.
    pub method: String,
    /// The request's `_meta`: its protocol version, client capabilities,
    /// progress token, and log level among them.
    pub meta: protocol::RequestMetaObject,
    /// The request's HTTP headers in the order they came, or `None` when it
    /// did not come over HTTP.  A value that is not UTF-8 is kept lossily.
    pub http_headers: Option<Vec<(String, String)>>,
    /// The access token the request was authenticated with.
    pub access_token: Option<AccessToken>,
    /// How the request's client connected, when the server knew.
    #[serde(default)]
    pub transport: Option<TransportKind>,
}

// Written by hand so that credentials never reach a log: the access token
// redacts itself, and every header whose name says it carries a credential,
// such as `x-api-key`, is redacted here.
impl std::fmt::Debug for RequestSnapshot {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        let headers = self.http_headers.as_ref().map(|headers| {
            let redacted = headers.iter().map(|(name, value)| {
                (
                    name,
                    if is_credential_header(name) {
                        REDACTED
                    } else {
                        value
                    },
                )
            });
            redacted.collect::<Vec<_>>()
        });
        f.debug_struct("RequestSnapshot")
            .field("request_id", &self.request_id)
            .field("method", &self.method)
            .field("meta", &self.meta)
            .field("http_headers", &headers)
            .field("access_token", &self.access_token)
            .field("transport", &self.transport)
            .finish()
    }
}

impl Context {
    /// A snapshot of this context's request, to restore later with
    /// [`Context::detached`].
    pub fn snapshot(&self) -> RequestSnapshot {
        match &self.inner.source {
            Source::Live(request) => RequestSnapshot {
                request_id: request.id.clone(),
                method: self.method().to_owned(),
                meta: request.meta.clone(),
                http_headers: self.header_pairs(),
                access_token: self.access_token(),
                transport: self.inner.transport,
            },
            Source::Detached { snapshot, .. } => RequestSnapshot::clone(snapshot),
        }
    }

    #[cfg(feature = "http-server")]
    fn header_pairs(&self) -> Option<Vec<(String, String)>> {
        self.all_http_headers().map(super::headers::to_pairs)
    }

    #[cfg(not(feature = "http-server"))]
    #[expect(
        clippy::unused_self,
        reason = "the http-server build reads the headers from self"
    )]
    fn header_pairs(&self) -> Option<Vec<(String, String)>> {
        None
    }
}
