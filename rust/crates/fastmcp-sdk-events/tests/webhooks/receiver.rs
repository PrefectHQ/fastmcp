//! A local TLS server that receives webhook deliveries, with a
//! certificate for localhost and 127.0.0.1 that no system trusts.

use std::{
    net::{Ipv4Addr, SocketAddr},
    sync::{Arc, Mutex},
    time::Duration,
};

use fastmcp::http::{HeaderMap, HeaderName, HeaderValue};
use serde_json::{Value, json};
use tokio::{
    io::{AsyncRead, AsyncReadExt, AsyncWriteExt},
    net::TcpListener,
    sync::mpsc,
};
use tokio_rustls::{
    TlsAcceptor,
    rustls::{
        ServerConfig,
        crypto::aws_lc_rs,
        pki_types::{CertificateDer, PrivateKeyDer, PrivatePkcs8KeyDer},
    },
};

/// One request the receiver read.
#[derive(Debug)]
pub(crate) struct Seen {
    pub(crate) head: String,
    pub(crate) headers: HeaderMap,
    pub(crate) body: Vec<u8>,
}

impl Seen {
    pub(crate) fn json(&self) -> Value {
        serde_json::from_slice(&self.body).unwrap()
    }

    pub(crate) fn header(&self, name: &str) -> &str {
        self.headers[name].to_str().unwrap()
    }

    /// The body's `type`, or `event` for an event.
    pub(crate) fn kind(&self) -> String {
        self.json()["type"].as_str().unwrap_or("event").to_owned()
    }
}

/// What the receiver answers: a status and body, raw bytes, or nothing
/// ever.
pub(crate) enum Reply {
    Status(u16, String),
    Raw(Vec<u8>),
    Hang,
}

type Replier = Arc<dyn Fn(&Seen) -> Reply + Send + Sync>;

pub(crate) struct Receiver {
    pub(crate) addr: SocketAddr,
    pub(crate) cert: reqwest::Certificate,
    seen: mpsc::UnboundedReceiver<Seen>,
    replier: Arc<Mutex<Replier>>,
}

/// Echoes a verification challenge and accepts everything else.
pub(crate) fn echo(seen: &Seen) -> Reply {
    let body = seen.json();
    if body["type"] == "verification" {
        return Reply::Status(200, json!({ "challenge": body["challenge"] }).to_string());
    }
    Reply::Status(200, String::new())
}

impl Receiver {
    pub(crate) async fn start() -> Self {
        let names = vec!["localhost".to_owned(), "127.0.0.1".to_owned()];
        let certified = rcgen::generate_simple_self_signed(names).unwrap();
        let der = certified.cert.der().clone();
        let key = PrivatePkcs8KeyDer::from(certified.signing_key.serialize_der());
        let config = ServerConfig::builder_with_provider(Arc::new(aws_lc_rs::default_provider()))
            .with_safe_default_protocol_versions()
            .unwrap()
            .with_no_client_auth()
            .with_single_cert(
                vec![CertificateDer::from(der.to_vec())],
                PrivateKeyDer::Pkcs8(key),
            )
            .unwrap();
        let acceptor = TlsAcceptor::from(Arc::new(config));
        let listener = TcpListener::bind((Ipv4Addr::LOCALHOST, 0)).await.unwrap();
        let addr = listener.local_addr().unwrap();
        let (sender, seen) = mpsc::unbounded_channel();
        let replier: Arc<Mutex<Replier>> = Arc::new(Mutex::new(Arc::new(echo)));
        let replying = Arc::clone(&replier);
        tokio::spawn(async move {
            loop {
                let (stream, _) = listener.accept().await.unwrap();
                let (acceptor, sender) = (acceptor.clone(), sender.clone());
                let reply = replying.lock().unwrap().clone();
                tokio::spawn(async move {
                    let Ok(mut stream) = acceptor.accept(stream).await else {
                        return;
                    };
                    let seen = read_request(&mut stream).await;
                    let answer = reply(&seen);
                    drop(sender.send(seen));
                    let bytes = match answer {
                        Reply::Status(status, body) => format!(
                            "HTTP/1.1 {status} X\r\nConnection: close\r\nContent-Length: {}\r\n\r\n{body}",
                            body.len()
                        )
                        .into_bytes(),
                        Reply::Raw(bytes) => bytes,
                        Reply::Hang => return std::future::pending().await,
                    };
                    drop(stream.write_all(&bytes).await);
                    drop(stream.shutdown().await);
                });
            }
        });
        let cert = reqwest::Certificate::from_der(&der).unwrap();
        Self {
            addr,
            cert,
            seen,
            replier,
        }
    }

    /// Answers each later request with what `reply` returns for it.
    pub(crate) fn reply(&self, reply: impl Fn(&Seen) -> Reply + Send + Sync + 'static) {
        *self.replier.lock().unwrap() = Arc::new(reply);
    }

    /// A URL on this receiver, by host name.
    pub(crate) fn url(&self, path: &str) -> String {
        format!("https://localhost:{}{path}", self.addr.port())
    }

    /// The next request, failing the test if none comes within ten
    /// seconds.
    pub(crate) async fn next(&mut self) -> Seen {
        let next = tokio::time::timeout(Duration::from_secs(10), self.seen.recv());
        next.await.expect("no request arrived").unwrap()
    }

    /// Every request received so far, without waiting.
    pub(crate) fn drain(&mut self) -> Vec<Seen> {
        std::iter::from_fn(|| self.seen.try_recv().ok()).collect()
    }
}

async fn read_request(stream: &mut (impl AsyncRead + Unpin)) -> Seen {
    let mut head = Vec::new();
    let mut byte = [0];
    while !head.ends_with(b"\r\n\r\n") && stream.read(&mut byte).await.unwrap_or(0) == 1 {
        head.push(byte[0]);
    }
    let head = String::from_utf8_lossy(&head).into_owned();
    let mut headers = HeaderMap::new();
    for line in head.lines().skip(1) {
        if let Some((name, value)) = line.split_once(':') {
            headers.append(
                HeaderName::from_bytes(name.trim().as_bytes()).unwrap(),
                HeaderValue::from_str(value.trim()).unwrap(),
            );
        }
    }
    let length: usize = headers
        .get("content-length")
        .map_or(0, |value| value.to_str().unwrap().parse().unwrap());
    let mut body = vec![0; length];
    drop(stream.read_exact(&mut body).await);
    Seen {
        head,
        headers,
        body,
    }
}
