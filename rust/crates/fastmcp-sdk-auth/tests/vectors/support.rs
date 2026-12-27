//! What the vector tests share: an HTTP endpoint that answers every request
//! the same way, and Python's view of a verified token.

use std::sync::{Arc, Mutex};

use axum::{
    Router,
    body::Body,
    http::{Request, StatusCode, header},
    response::IntoResponse,
};
use fastmcp::AccessToken;
use serde_json::{Value, json};
use tokio::{net::TcpListener, task::JoinHandle};

/// The parts of a request that the introspection vectors record.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub(crate) struct Sent {
    pub(crate) method: String,
    pub(crate) authorization: String,
    pub(crate) content_type: String,
    pub(crate) accept: String,
    pub(crate) body: String,
}

/// An endpoint on a loopback port that answers every request with one
/// status and body, and keeps the last request, until it is dropped.
pub(crate) struct Endpoint {
    pub(crate) url: String,
    last: Arc<Mutex<Sent>>,
    server: JoinHandle<()>,
}

impl Endpoint {
    pub(crate) async fn start(status: u16, body: impl Into<String>) -> Self {
        let body: String = body.into();
        let status = StatusCode::from_u16(status).unwrap();
        let last = Arc::new(Mutex::new(Sent::default()));
        let recorded = last.clone();
        let app = Router::new().fallback(move |request: Request<Body>| {
            let (body, recorded) = (body.clone(), recorded.clone());
            async move {
                let (parts, body_in) = request.into_parts();
                let header = |name: header::HeaderName| {
                    let value = parts
                        .headers
                        .get(name)
                        .map(|v| v.to_str().unwrap().to_owned());
                    value.unwrap_or_default()
                };
                let bytes = axum::body::to_bytes(body_in, usize::MAX).await.unwrap();
                let sent = Sent {
                    method: parts.method.to_string(),
                    authorization: header(header::AUTHORIZATION),
                    content_type: header(header::CONTENT_TYPE),
                    accept: header(header::ACCEPT),
                    body: String::from_utf8(bytes.to_vec()).unwrap(),
                };
                *recorded.lock().unwrap() = sent;
                (status, [(header::CONTENT_TYPE, "application/json")], body).into_response()
            }
        });
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let url = format!("http://{}", listener.local_addr().unwrap());
        let server = tokio::spawn(async move { axum::serve(listener, app).await.unwrap() });
        Self { url, last, server }
    }

    pub(crate) fn last(&self) -> Sent {
        self.last.lock().unwrap().clone()
    }
}

impl Drop for Endpoint {
    fn drop(&mut self) {
        self.server.abort();
    }
}

/// `token` as Python's `AccessToken` serializes, with only the fields that
/// `expected` has.
pub(crate) fn as_python(token: &AccessToken, expected: &Value) -> Value {
    let mut python = json!({
        "client_id": token.client_id,
        "scopes": token.scopes,
        "expires_at": token.expires_at,
        "subject": token.subject,
        "resource": token.resource,
        "claims": token.claims,
    });
    let fields = expected.as_object().unwrap();
    python
        .as_object_mut()
        .unwrap()
        .retain(|name, _| fields.contains_key(name));
    python
}

/// Python's `str | list[str]` options as a list.
pub(crate) fn one_or_many(value: Option<&Value>) -> Vec<String> {
    match value {
        Some(Value::String(one)) => vec![one.clone()],
        Some(Value::Array(many)) => many
            .iter()
            .map(|v| v.as_str().unwrap().to_owned())
            .collect(),
        _ => Vec::new(),
    }
}
