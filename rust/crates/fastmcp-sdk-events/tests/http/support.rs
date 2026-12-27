//! A server with the events extension behind its real HTTP service, and
//! requests to it as a 2026-07-28 client sends them.

use axum::body::Body;
use base64::{Engine as _, prelude::BASE64_STANDARD};
use fastmcp::{AccessToken, FastMCP, Running, transport::HttpService};
use http::{Request, StatusCode};
use http_body_util::BodyExt as _;
use serde_json::{Value, json};
use tower::ServiceExt as _;

/// A started server and its HTTP service.
pub(crate) struct Harness {
    pub(crate) service: HttpService,
    pub(crate) running: Running,
}

impl Harness {
    pub(crate) async fn new(mcp: FastMCP) -> Self {
        // Logged fields are only evaluated when a subscriber listens.
        drop(tracing_subscriber::fmt().with_test_writer().try_init());
        let running = mcp.start().await.unwrap();
        let service = mcp.http_service().unwrap();
        Self { service, running }
    }

    pub(crate) async fn stop(self) {
        self.service.shutdown();
        self.running.stop().await;
    }

    /// Sends `method` with `params`, and returns the status and every
    /// JSON-RPC message of the answer.
    pub(crate) async fn call(&self, method: &str, params: Value) -> (StatusCode, Vec<Value>) {
        self.call_with(Call::new(method, params)).await
    }

    pub(crate) async fn call_with(&self, call: Call) -> (StatusCode, Vec<Value>) {
        let response = self.service.clone().oneshot(call.request()).await.unwrap();
        let status = response.status();
        let body = response.into_body().collect().await.unwrap().to_bytes();
        (status, messages(&String::from_utf8_lossy(&body)))
    }

    /// The result of `method`, or panics with the error.
    pub(crate) async fn result(&self, method: &str, params: Value) -> Value {
        let (_, messages) = self.call(method, params).await;
        let last = messages.last().cloned().unwrap();
        assert!(last.get("error").is_none(), "{last}");
        last["result"].clone()
    }

    /// The error of `method`, or panics with the result.
    pub(crate) async fn error(&self, method: &str, params: Value) -> Value {
        let (_, messages) = self.call(method, params).await;
        messages.last().cloned().unwrap()["error"].clone()
    }

    /// Opens an `events/stream`, and returns its messages as they come.
    pub(crate) async fn stream(&self, call: Call) -> Stream {
        let response = self.service.clone().oneshot(call.request()).await.unwrap();
        Stream {
            status: response.status(),
            body: Body::new(response.into_body()),
            pending: String::new(),
        }
    }
}

/// One request: its method, params, and any headers to change.
pub(crate) struct Call {
    pub(crate) method: String,
    pub(crate) params: Value,
    pub(crate) id: Value,
    pub(crate) headers: Vec<(String, http::HeaderValue)>,
    pub(crate) token: Option<AccessToken>,
}

impl Call {
    pub(crate) fn new(method: &str, params: Value) -> Self {
        let mut params = params;
        params["_meta"] = meta();
        let mut headers = vec![
            ("mcp-protocol-version".to_owned(), value("2026-07-28")),
            ("mcp-method".to_owned(), value(method)),
        ];
        if let Some(name) = params.get("name").and_then(Value::as_str) {
            headers.push(("mcp-name".to_owned(), value(&encode(name))));
        }
        Self {
            method: method.to_owned(),
            params,
            id: json!(7),
            headers,
            token: None,
        }
    }

    /// The call with the header `name` set to `value`, or removed when
    /// `value` is `None`.
    pub(crate) fn header(mut self, name: &str, value: Option<&str>) -> Self {
        self.headers.retain(|(n, _)| n != name);
        if let Some(text) = value {
            self.headers.push((name.to_owned(), self::value(text)));
        }
        self
    }

    /// The call with one more `name` header, of any bytes a header may hold.
    pub(crate) fn also(mut self, name: &str, bytes: &[u8]) -> Self {
        let value = http::HeaderValue::from_bytes(bytes).unwrap();
        self.headers.push((name.to_owned(), value));
        self
    }

    /// The call as an authenticated caller, as the bearer layer leaves it.
    pub(crate) fn token(mut self, token: AccessToken) -> Self {
        self.token = Some(token);
        self
    }

    fn request(self) -> Request<Body> {
        let body = json!({ "jsonrpc": "2.0", "id": self.id, "method": self.method, "params": self.params });
        let builder = Request::post("/mcp")
            .header("host", "localhost")
            .header("accept", "application/json, text/event-stream")
            .header("content-type", "application/json");
        let builder = self
            .headers
            .iter()
            .fold(builder, |b, (n, v)| b.header(n, v));
        let mut request = builder.body(Body::from(body.to_string())).unwrap();
        if let Some(token) = self.token {
            request.extensions_mut().insert(token);
        }
        request
    }
}

fn value(text: &str) -> http::HeaderValue {
    http::HeaderValue::from_str(text).unwrap()
}

/// A header value as a client encodes it: base64-wrapped when it is not
/// plain visible ASCII.
pub(crate) fn encode(value: &str) -> String {
    if value.chars().all(|c| c.is_ascii_graphic() || c == ' ') && value.trim() == value {
        value.to_owned()
    } else {
        format!("=?base64?{}?=", BASE64_STANDARD.encode(value))
    }
}

pub(crate) fn meta() -> Value {
    json!({
        "io.modelcontextprotocol/protocolVersion": "2026-07-28",
        "io.modelcontextprotocol/clientInfo": {"name": "test", "version": "1"},
        "io.modelcontextprotocol/clientCapabilities": {},
    })
}

/// The JSON messages of an SSE or JSON body.
fn messages(body: &str) -> Vec<Value> {
    if let Ok(value) = serde_json::from_str::<Value>(body) {
        return vec![value];
    }
    body.lines()
        .filter_map(|line| line.strip_prefix("data:"))
        .filter_map(|data| serde_json::from_str(data.trim()).ok())
        .collect()
}

/// An open `events/stream` response.
pub(crate) struct Stream {
    pub(crate) status: StatusCode,
    body: Body,
    pending: String,
}

impl Stream {
    /// The next JSON-RPC message, or `None` when the stream ended.
    pub(crate) async fn next(&mut self) -> Option<Value> {
        loop {
            if let Some(end) = self.pending.find("\n\n") {
                let event: String = self.pending.drain(..end + 2).collect();
                if let Some(message) = messages(&event).into_iter().next() {
                    return Some(message);
                }
                continue;
            }
            let frame = self.body.frame().await?.ok()?;
            if let Ok(data) = frame.into_data() {
                self.pending.push_str(&String::from_utf8_lossy(&data));
            }
        }
    }

    /// The next frame's kind, such as `active`, and its params.
    pub(crate) async fn frame(&mut self) -> (String, Value) {
        let message = self.next().await.unwrap();
        let method = message["method"].as_str().unwrap_or_default();
        let kind = method
            .strip_prefix("notifications/events/")
            .unwrap_or(method);
        (
            kind.to_owned(),
            message.get("params").cloned().unwrap_or(message),
        )
    }
}

/// A token for `client`, with `subject`.
pub(crate) fn token(client: &str, subject: &str) -> AccessToken {
    let mut token = AccessToken::new("t", client, Vec::new());
    token.subject = Some(subject.to_owned());
    token
}
