//! Answering requests for the card.

use std::{convert::Infallible, fmt::Write, sync::Arc};

use bytes::Bytes;
use http::{HeaderMap, HeaderValue, Method, Request, Response, StatusCode, header, uri::Authority};
use http_body_util::{BodyExt, Full, combinators::BoxBody};
use rmcp::handler::server::ServerHandler;
use sha2::{Digest, Sha256};

use super::{MEDIA_TYPE, ServerCard, ServerCardConfig};
use crate::{
    Error,
    server::{handle::ServerHandle, handler::Handler},
};

/// The path segment that follows the MCP endpoint's path.
const SUFFIX: &str = "/server-card";

/// How long a client may reuse a card without asking again.
const CACHE_CONTROL: &str = "public, max-age=3600";

type Reply = Response<BoxBody<Bytes, Infallible>>;

/// The path of the card for an endpoint at `mcp_path`.
pub(in crate::transport) fn card_path(mcp_path: &str) -> String {
    format!("{}{SUFFIX}", mcp_path.trim_end_matches('/'))
}

/// A server's card, answered from the server's live identity.
#[derive(Clone)]
pub(in crate::transport) struct CardService {
    config: Arc<ServerCardConfig>,
    server: ServerHandle,
    versions: Vec<rmcp::model::ProtocolVersion>,
    mcp_path: Arc<str>,
}

impl CardService {
    /// The card for `server`'s endpoint at `mcp_path`, or an error when the
    /// configuration cannot give a valid card.
    pub(in crate::transport) fn new(
        config: ServerCardConfig,
        server: ServerHandle,
        handler: &Handler,
        mcp_path: &str,
    ) -> Result<Self, Error> {
        if mcp_path.trim_end_matches('/').ends_with(SUFFIX) {
            return Err(Error::InvalidRoute {
                path: mcp_path.to_owned(),
                reason: "the endpoint's path ends in /server-card, which the card needs",
            });
        }
        let versions = handler.supported_protocol_versions().into_owned();
        config.check(&server.info().server_info, &versions)?;
        Ok(Self {
            config: Arc::new(config),
            server,
            versions,
            mcp_path: mcp_path.into(),
        })
    }

    /// Whether `request` is for the card: at the card's path under the
    /// endpoint's, or, when an application nests the service under the
    /// endpoint's path and the service sees only what follows it, at the
    /// suffix alone.
    pub(in crate::transport) fn is_for<B>(&self, request: &Request<B>) -> bool {
        let path = request.uri().path();
        path == SUFFIX || path == card_path(&self.mcp_path)
    }

    /// The card's response to `request`, which [`is_for`](Self::is_for) is
    /// true of.
    pub(in crate::transport) fn respond<B>(&self, request: &Request<B>) -> Reply {
        let Some(url) = self.request_url(request) else {
            return empty(StatusCode::BAD_REQUEST);
        };
        let info = self.server.info();
        let card = self.config.card(&info.server_info, &self.versions, &url);
        reply(
            request.method(),
            request.headers(),
            &card,
            !self.config.has_url(),
        )
    }

    /// The URL of the endpoint as this request reached it, or `None` when
    /// the card needs it and the `Host` is not a plain authority.  The
    /// header is attacker-controlled, so only a host and an optional port
    /// reach the card.  Forwarding headers are ignored: the server cannot
    /// tell a trusted proxy from a client, so a server behind one sets the
    /// URL in its configuration.
    fn request_url<B>(&self, request: &Request<B>) -> Option<String> {
        if self.config.has_url() {
            return Some(String::new());
        }
        let scheme = request.uri().scheme_str().unwrap_or("http");
        let host = super::super::http::request_host(request);
        let authority = host.parse::<Authority>().ok()?;
        (authority.as_str() == host && !host.contains('@'))
            .then(|| format!("{scheme}://{host}{}", self.mcp_path))
    }
}

fn empty(status: StatusCode) -> Reply {
    let mut response = Response::new(Full::new(Bytes::new()).boxed());
    *response.status_mut() = status;
    response
}

/// The headers a browser needs to read the card from any origin.
fn cors(response: &mut Reply) {
    let headers = response.headers_mut();
    for (name, value) in [
        (header::ACCESS_CONTROL_ALLOW_ORIGIN, "*"),
        (header::ACCESS_CONTROL_ALLOW_METHODS, "GET"),
        (
            header::ACCESS_CONTROL_ALLOW_HEADERS,
            "Content-Type, If-None-Match",
        ),
        (header::ACCESS_CONTROL_EXPOSE_HEADERS, "ETag"),
    ] {
        headers.insert(name, HeaderValue::from_static(value));
    }
}

fn reply(method: &Method, request: &HeaderMap, card: &ServerCard, varies_on_host: bool) -> Reply {
    let mut response = match *method {
        Method::OPTIONS => empty(StatusCode::NO_CONTENT),
        Method::GET | Method::HEAD => document(method, request, card, varies_on_host),
        _ => {
            let mut response = empty(StatusCode::METHOD_NOT_ALLOWED);
            let allow = HeaderValue::from_static("GET, HEAD, OPTIONS");
            response.headers_mut().insert(header::ALLOW, allow);
            response
        }
    };
    cors(&mut response);
    response
}

fn document(
    method: &Method,
    request: &HeaderMap,
    card: &ServerCard,
    varies_on_host: bool,
) -> Reply {
    if !acceptable(request) {
        return empty(StatusCode::NOT_ACCEPTABLE);
    }
    let body = serde_json::to_vec(card).unwrap_or_default();
    let etag = etag(&body);
    let unchanged = request
        .get(header::IF_NONE_MATCH)
        .and_then(|value| value.to_str().ok())
        .is_some_and(|value| matches_tag(value, &etag));
    let mut response = if unchanged {
        empty(StatusCode::NOT_MODIFIED)
    } else {
        let length = body.len();
        let body = if *method == Method::HEAD {
            Bytes::new()
        } else {
            Bytes::from(body)
        };
        let mut response = Response::new(Full::new(body).boxed());
        let headers = response.headers_mut();
        headers.insert(header::CONTENT_TYPE, HeaderValue::from_static(MEDIA_TYPE));
        headers.insert(header::CONTENT_LENGTH, HeaderValue::from(length));
        response
    };
    let headers = response.headers_mut();
    headers.insert(
        header::CACHE_CONTROL,
        HeaderValue::from_static(CACHE_CONTROL),
    );
    // The tag is quotes and hex digits, which are always a valid value.
    headers.extend(
        HeaderValue::from_str(&etag)
            .ok()
            .map(|tag| (header::ETAG, tag)),
    );
    if varies_on_host {
        headers.insert(header::VARY, HeaderValue::from_static("Host"));
    }
    response
}

/// A strong entity tag from a hash of the document.
fn etag(body: &[u8]) -> String {
    let digest = Sha256::digest(body);
    let hex = digest.iter().take(16).fold(String::new(), |mut hex, byte| {
        // Writing to a String cannot fail.
        let _ = write!(hex, "{byte:02x}");
        hex
    });
    format!("\"{hex}\"")
}

/// Whether an `If-None-Match` value names `etag`, by weak comparison.
fn matches_tag(value: &str, etag: &str) -> bool {
    value
        .split(',')
        .map(str::trim)
        .any(|tag| tag == "*" || tag.strip_prefix("W/").unwrap_or(tag) == etag)
}

/// Whether the `Accept` header, when there is one, allows the card's media
/// type or JSON.  Media types compare without regard to case, and a range
/// with `q=0` is one the client refuses.
fn acceptable(request: &HeaderMap) -> bool {
    let Some(accept) = request.get(header::ACCEPT) else {
        return true;
    };
    let accept = accept.to_str().unwrap_or_default().to_ascii_lowercase();
    accept.split(',').any(|range| {
        let mut parts = range.split(';').map(str::trim);
        let media = parts.next().unwrap_or_default();
        let refused = parts
            .filter_map(|parameter| parameter.strip_prefix("q="))
            .any(|quality| quality.parse::<f32>().is_ok_and(|quality| quality <= 0.0));
        !refused && ["*/*", "application/*", "application/json", MEDIA_TYPE].contains(&media)
    })
}
