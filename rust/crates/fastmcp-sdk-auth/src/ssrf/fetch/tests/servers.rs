//! Local servers the fetcher's tests reach: a TLS server for example.com,
//! an HTTP CONNECT proxy, and listeners that hang or hang up.

use std::{
    net::{Ipv4Addr, SocketAddr},
    sync::Arc,
};

use tokio::{
    io::{AsyncRead, AsyncReadExt, AsyncWriteExt},
    net::{TcpListener, TcpStream},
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

/// A request the TLS server received: the server name the client sent in
/// its TLS handshake, and the request's head.
#[derive(Debug)]
pub(super) struct Seen {
    pub(super) sni: Option<String>,
    pub(super) head: String,
}

/// A TLS server on 127.0.0.1 with a certificate for example.com and
/// 127.0.0.1 that no system trusts.
pub(super) struct TlsServer {
    pub(super) addr: SocketAddr,
    pub(super) cert: reqwest::Certificate,
    pub(super) seen: mpsc::UnboundedReceiver<Seen>,
}

/// Starts a TLS server that answers each request with what `reply` returns
/// for its head, written as it is before the connection closes, or never
/// answers when `reply` returns `None`.
pub(super) async fn tls_server(
    reply: impl Fn(&str) -> Option<Vec<u8>> + Send + Sync + 'static,
) -> TlsServer {
    let names = vec!["example.com".to_owned(), "127.0.0.1".to_owned()];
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
    let reply = Arc::new(reply);
    tokio::spawn(async move {
        loop {
            let (stream, _) = listener.accept().await.unwrap();
            let (acceptor, sender, reply) = (acceptor.clone(), sender.clone(), reply.clone());
            tokio::spawn(async move {
                let Ok(mut stream) = acceptor.accept(stream).await else {
                    return;
                };
                let sni = stream.get_ref().1.server_name().map(str::to_owned);
                let head = read_head(&mut stream).await;
                let answer = reply(&head);
                drop(sender.send(Seen { sni, head }));
                let Some(answer) = answer else {
                    return std::future::pending().await;
                };
                drop(stream.write_all(&answer).await);
                drop(stream.shutdown().await);
            });
        }
    });
    let cert = reqwest::Certificate::from_der(&der).unwrap();
    TlsServer { addr, cert, seen }
}

/// Reads a request's head, up to its blank line.
async fn read_head(stream: &mut (impl AsyncRead + Unpin)) -> String {
    let mut head = Vec::new();
    let mut byte = [0];
    while !head.ends_with(b"\r\n\r\n") && stream.read(&mut byte).await.unwrap_or(0) == 1 {
        head.push(byte[0]);
    }
    String::from_utf8_lossy(&head).into_owned()
}

/// An HTTP proxy that answers CONNECT for any target by tunneling to
/// `backend`, and reports each CONNECT target.
pub(super) async fn connect_proxy(
    backend: SocketAddr,
) -> (SocketAddr, mpsc::UnboundedReceiver<String>) {
    let listener = TcpListener::bind((Ipv4Addr::LOCALHOST, 0)).await.unwrap();
    let addr = listener.local_addr().unwrap();
    let (sender, targets) = mpsc::unbounded_channel();
    tokio::spawn(async move {
        loop {
            let (mut client, _) = listener.accept().await.unwrap();
            let sender = sender.clone();
            tokio::spawn(async move {
                let head = read_head(&mut client).await;
                let target = head.split(' ').nth(1).unwrap_or_default().to_owned();
                drop(sender.send(target));
                let mut upstream = TcpStream::connect(backend).await.unwrap();
                let established = b"HTTP/1.1 200 Connection established\r\n\r\n";
                client.write_all(established).await.unwrap();
                drop(tokio::io::copy_bidirectional(&mut client, &mut upstream).await);
            });
        }
    });
    (addr, targets)
}

/// A listener that accepts each connection and then either holds it open
/// without a word, or closes it at once.
pub(super) async fn silent_listener(hang_up: bool) -> SocketAddr {
    let listener = TcpListener::bind((Ipv4Addr::LOCALHOST, 0)).await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        loop {
            let (stream, _) = listener.accept().await.unwrap();
            if !hang_up {
                tokio::spawn(async move {
                    let _held = stream;
                    std::future::pending::<()>().await;
                });
            }
        }
    });
    addr
}

/// A complete HTTP/1.1 response with `status`, `headers`, and `body`, as
/// the reply a [`tls_server`] sends.
#[expect(
    clippy::unnecessary_wraps,
    reason = "a server's reply is an Option, where None never answers"
)]
pub(super) fn response(status: &str, headers: &[&str], body: &str) -> Option<Vec<u8>> {
    let mut text = format!("HTTP/1.1 {status}\r\nConnection: close\r\n");
    for header in headers {
        text.push_str(header);
        text.push_str("\r\n");
    }
    text.push_str("\r\n");
    text.push_str(body);
    Some(text.into_bytes())
}
