//! One signed POST to a callback URL.  The URL came from a client, so the
//! host is resolved once, every address it resolves to must be public, and
//! the connection goes only to those addresses: a second DNS answer cannot
//! point it somewhere else.  No proxy is used and no redirect is followed.

use std::{
    error::Error as StdError,
    io,
    net::{IpAddr, SocketAddr},
    time::SystemTime,
};

use reqwest::{StatusCode, redirect::Policy};
use serde_json::Value;
use url::{Host, Url};

use super::{
    Webhooks,
    sign::{
        SUBSCRIPTION_ID_HEADER, WEBHOOK_ID_HEADER, WEBHOOK_SIGNATURE_HEADER,
        WEBHOOK_TIMESTAMP_HEADER, secret_bytes, sign,
    },
};

/// The most of an answer that is read.  Only a verification answer is
/// used, and it holds one short challenge.
const MAX_ANSWER: usize = 64 * 1024;

/// A delivery attempt that failed, in one of the categories SEP-3415
/// names: `connection_refused`, `tls_error`, `timeout`, `http_4xx`, or
/// `http_5xx`.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) struct Failure {
    pub(super) category: &'static str,
    /// Whether the event is worth sending again.  A 410 or a 413 says it is
    /// not.
    pub(super) retry: bool,
}

const REFUSED: Failure = Failure {
    category: "connection_refused",
    retry: true,
};

const TIMEOUT: Failure = Failure {
    category: "timeout",
    retry: true,
};

impl Webhooks {
    /// POSTs `payload` to `url`, signed with `secret`, and returns the
    /// answer's body, at most [`MAX_ANSWER`] bytes of it.  The whole
    /// attempt, from resolving the host to reading the answer, gets the
    /// configured timeout: a client's own timeouts bound each wait, and a
    /// receiver trickling its answer would otherwise hold the delivery.
    pub(super) async fn post(
        &self,
        url: &str,
        secret: &str,
        message_id: &str,
        subscription_id: &str,
        payload: &Value,
    ) -> Result<Vec<u8>, Failure> {
        let attempt = self.post_once(url, secret, message_id, subscription_id, payload);
        tokio::time::timeout(self.config.timeout, attempt)
            .await
            .unwrap_or(Err(TIMEOUT))
    }

    async fn post_once(
        &self,
        url: &str,
        secret: &str,
        message_id: &str,
        subscription_id: &str,
        payload: &Value,
    ) -> Result<Vec<u8>, Failure> {
        // `events/subscribe` checked both before storing them.
        let mut url = Url::parse(url).map_err(|_| REFUSED)?;
        let key = secret_bytes(secret).map_err(|_| REFUSED)?;
        let host = url.host().ok_or(REFUSED)?.to_owned();
        let port = url.port_or_known_default().unwrap_or(443);
        let addrs = self.pinned(&host, port).await?;
        // Credentials in the URL are the receiver's business, not a header
        // this server sends.
        let _ = url.set_username("");
        let _ = url.set_password(None);
        let body = serde_json::to_vec(payload).map_err(|_| REFUSED)?;
        let timestamp = SystemTime::now()
            .duration_since(SystemTime::UNIX_EPOCH)
            .map_or(0, |since| since.as_secs());
        let timestamp = i64::try_from(timestamp).unwrap_or(i64::MAX);
        let signature = sign(&key, message_id, timestamp, &body);
        let client = self.client(&host, &addrs).map_err(|_| REFUSED)?;
        let mut response = client
            .post(url)
            .header("content-type", "application/json")
            .header(WEBHOOK_ID_HEADER, message_id)
            .header(WEBHOOK_TIMESTAMP_HEADER, timestamp.to_string())
            .header(WEBHOOK_SIGNATURE_HEADER, signature)
            .header(SUBSCRIPTION_ID_HEADER, subscription_id)
            .body(body)
            .send()
            .await?;
        let status = response.status();
        if !status.is_success() {
            return Err(rejected(status));
        }
        let mut answer = Vec::new();
        while answer.len() < MAX_ANSWER {
            let Some(chunk) = response.chunk().await? else {
                break;
            };
            answer.extend_from_slice(&chunk);
        }
        answer.truncate(MAX_ANSWER);
        Ok(answer)
    }

    /// The addresses `host` resolves to now, after checking every one.  A
    /// refused address fails like an unreachable host, so the error tells
    /// the client nothing about the server's own network.
    async fn pinned(&self, host: &Host, port: u16) -> Result<Vec<SocketAddr>, Failure> {
        let ips: Vec<IpAddr> = match host {
            Host::Ipv4(ip) => vec![IpAddr::V4(*ip)],
            Host::Ipv6(ip) => vec![IpAddr::V6(*ip)],
            Host::Domain(name) => tokio::net::lookup_host((name.as_str(), port))
                .await
                .map_err(|_| REFUSED)?
                .map(|addr| addr.ip().to_canonical())
                .collect(),
        };
        let refused =
            |ip: &IpAddr| !self.config.allow_private && !fastmcp_auth::ssrf::is_allowed(*ip);
        if ips.is_empty() || ips.iter().any(refused) {
            return Err(REFUSED);
        }
        Ok(ips
            .into_iter()
            .map(|ip| SocketAddr::new(ip, port))
            .collect())
    }

    /// A client for one POST, which connects only to `addrs`.  It keeps no
    /// connections: deliveries to hosts that share an address must not
    /// share a TLS connection made for one of them.
    fn client(&self, host: &Host, addrs: &[SocketAddr]) -> reqwest::Result<reqwest::Client> {
        let builder = reqwest::Client::builder()
            .no_proxy()
            .redirect(Policy::none())
            .https_only(true)
            .http1_only()
            .pool_max_idle_per_host(0)
            .tls_certs_merge(self.config.roots.clone());
        let builder = match host {
            Host::Domain(name) => builder.resolve_to_addrs(name, addrs),
            Host::Ipv4(_) | Host::Ipv6(_) => builder,
        };
        builder.build()
    }
}

/// The failure an answer with `status` is: 410 and 413 say not to send the
/// event again, and anything else outside 2xx is retried.
fn rejected(status: StatusCode) -> Failure {
    let retry = !matches!(status.as_u16(), 410 | 413);
    let category = if status.is_client_error() {
        "http_4xx"
    } else {
        "http_5xx"
    };
    Failure { category, retry }
}

/// The failure a client error is: a TLS handshake that failed, which
/// rustls reports as invalid data, or any other failure to reach the
/// receiver.  The client has no timeout of its own: [`Webhooks::post`]
/// bounds the whole attempt.
impl From<reqwest::Error> for Failure {
    fn from(error: reqwest::Error) -> Self {
        let mut source: Option<&(dyn StdError + 'static)> = error.source();
        while let Some(cause) = source {
            if tls_cause(cause) {
                return Self {
                    category: "tls_error",
                    retry: true,
                };
            }
            source = cause.source();
        }
        REFUSED
    }
}

fn tls_cause(cause: &(dyn StdError + 'static)) -> bool {
    cause.is::<tokio_rustls::rustls::Error>()
        || cause.downcast_ref::<io::Error>().is_some_and(|io| {
            io.kind() == io::ErrorKind::InvalidData
                || io.get_ref().is_some_and(|inner| tls_cause(inner))
        })
}

#[cfg(test)]
mod tests;
