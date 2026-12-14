//! Send a bounded request and translate its response to MCP.
use super::{OpenApiProvider, Operation, body::latin1};
use base64::{Engine, engine::general_purpose::STANDARD};
use fastmcp::{
    Context,
    middleware::RequestError,
    protocol::{
        CallToolResult, ContentBlock, MetaObject, ReadResourceResult, ResourceContents, Tool,
    },
};
use futures::future::BoxFuture;
use reqwest::{
    Client, Request, Response,
    header::{CONTENT_TYPE, LOCATION},
};
use serde_json::{Map, Value, json};

pub(super) trait Execute: Send + Sync + std::fmt::Debug {
    fn send(&self, request: Request) -> BoxFuture<'_, reqwest::Result<Response>>;
}

impl Execute for Client {
    fn send(&self, request: Request) -> BoxFuture<'_, reqwest::Result<Response>> {
        Box::pin(self.execute(request))
    }
}

const TIMEOUT: &str = "Upstream request timed out, please retry";
const RATE_LIMIT: &str = "Rate limited by upstream API, please retry later";

fn transport(err: reqwest::Error) -> String {
    if err.without_url().is_timeout() {
        TIMEOUT
    } else {
        "the request to the API failed"
    }
    .into()
}

pub(super) struct Reply {
    media: String,
    bytes: Vec<u8>,
}

impl OpenApiProvider {
    async fn execute(&self, request: Request) -> Result<Reply, String> {
        let mut res = self.client.send(request).await.map_err(transport)?;
        let status = res.status();
        if status.as_u16() == 429 {
            return Err(RATE_LIMIT.into());
        }
        let media = res
            .headers()
            .get(CONTENT_TYPE)
            .and_then(|v| v.to_str().ok())
            .unwrap_or_default()
            .to_ascii_lowercase();
        let mut bytes = Vec::new();
        while let Some(chunk) = res.chunk().await.map_err(transport)? {
            if chunk.len() > self.limit - bytes.len() {
                return Err(format!(
                    "the API's response is larger than {} bytes",
                    self.limit
                ));
            }
            bytes.extend_from_slice(&chunk);
        }
        let reply = Reply { media, bytes };
        if !status.is_success() {
            return Err(reply.failure(&res));
        }
        Ok(reply)
    }

    pub(super) async fn send(
        &self,
        op: &Operation,
        args: Map<String, Value>,
        ctx: &Context,
        subject: &str,
    ) -> Result<Reply, RequestError> {
        let result = match self.request(op, args, ctx.http_headers()) {
            Err(error) => Err(format!(
                "Error building request for {} {}: {error}",
                op.method, op.path
            )),
            Ok(req) => tokio::time::timeout(self.timeout, self.execute(req))
                .await
                .unwrap_or_else(|_| Err(TIMEOUT.into())),
        };
        result.map_err(|message| match message.as_str() {
            TIMEOUT | RATE_LIMIT => RequestError::new(message),
            _ => failure(ctx, subject, &message),
        })
    }
}

fn failure(ctx: &Context, subject: &str, message: &str) -> RequestError {
    RequestError::new(if ctx.mask_error_details() {
        subject.to_owned()
    } else {
        format!("{subject}: {message}")
    })
}

impl Reply {
    fn text(&self) -> String {
        if latin1(&self.media) {
            self.bytes.iter().copied().map(char::from).collect()
        } else {
            String::from_utf8_lossy(&self.bytes).into_owned()
        }
    }

    fn failure(&self, res: &Response) -> String {
        let status = res.status();
        let mut message = format!(
            "HTTP error {}: {}",
            status.as_u16(),
            status.canonical_reason().unwrap_or_default()
        );
        if status.is_redirection()
            && let Some(location) = res.headers().get(LOCATION).and_then(|v| v.to_str().ok())
        {
            message.push_str(" - Location: ");
            message.push_str(location);
        }
        let text = self.text();
        let start = text.trim_start().to_ascii_lowercase();
        if !text.is_empty()
            && !self.media.starts_with("text/html")
            && !self.media.starts_with("application/xhtml+xml")
            && !start.starts_with("<html")
            && !start.starts_with("<!doctype html")
        {
            message.push_str(" - ");
            message.extend(text.chars().take(1000));
            if text.chars().nth(1000).is_some() {
                message.push_str("… (truncated)");
            }
        }
        message
    }

    pub(super) fn tool(&self, tool: &Tool) -> CallToolResult {
        let Ok(value) = serde_json::from_slice::<Value>(&self.bytes) else {
            return CallToolResult::success(vec![ContentBlock::text(self.text())]);
        };
        let wrap = !value.is_object()
            || tool
                .output_schema
                .as_ref()
                .is_some_and(|s| s.get("x-fastmcp-wrap-result") == Some(&Value::Bool(true)));
        let mut result =
            CallToolResult::structured(if wrap { json!({"result":value}) } else { value });
        if wrap && tool.output_schema.is_none() {
            let mut meta = MetaObject::new();
            meta.insert("fastmcp".into(), json!({"wrap_result":true}));
            result.meta = Some(meta);
        }
        result
    }

    pub(super) fn resource(
        &self,
        uri: &str,
        mime: Option<&str>,
        ctx: &Context,
        subject: &str,
    ) -> Result<ReadResourceResult, RequestError> {
        let media = self.media.split(';').next().unwrap_or_default().trim();
        let contents = if media == "application/json" || media.ends_with("+json") {
            let value: Value = serde_json::from_slice(&self.bytes).map_err(|e| {
                failure(
                    ctx,
                    subject,
                    &format!("the API's response is not valid JSON: {e}"),
                )
            })?;
            ResourceContents::text(value.to_string(), uri).with_mime_type(media)
        } else {
            let item = if media.starts_with("text/") || media == "application/xml" {
                ResourceContents::text(self.text(), uri)
            } else {
                ResourceContents::blob(STANDARD.encode(&self.bytes), uri)
            };
            item.with_mime_type(mime.unwrap_or("application/json"))
        };
        Ok(ReadResourceResult::new(vec![contents]))
    }
}
