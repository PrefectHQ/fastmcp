//! The connect gate: what it sees, how long a fetch holds its admission,
//! and a refusal.

use std::{
    net::IpAddr,
    sync::{Arc, Mutex},
};

use super::{connect_proxy, proxied, relaxed, response, tls_server};
use crate::ssrf::{ConnectGate, Error};

/// A gate that records the addresses it is shown and how many admissions
/// are held, and admits only while `open`.
#[derive(Debug, Default)]
struct Recorder {
    open: bool,
    seen: Mutex<Vec<Vec<IpAddr>>>,
    held: Arc<Mutex<usize>>,
}

/// An admission that counts itself in `held` until it drops.
struct Held(Arc<Mutex<usize>>);

impl Drop for Held {
    fn drop(&mut self) {
        *self.0.lock().unwrap() -= 1;
    }
}

impl ConnectGate for Recorder {
    fn admit(&self, addrs: &[IpAddr]) -> Result<Box<dyn Send>, String> {
        self.seen.lock().unwrap().push(addrs.to_vec());
        if !self.open {
            return Err("too many fetches to this address".to_owned());
        }
        *self.held.lock().unwrap() += 1;
        Ok(Box::new(Held(self.held.clone())))
    }
}

fn gate(open: bool) -> Arc<Recorder> {
    Arc::new(Recorder {
        open,
        ..Recorder::default()
    })
}

#[tokio::test]
async fn the_gate_sees_the_checked_addresses_and_the_fetch_releases_its_admission() {
    let server = tls_server(|_| response("200 OK", &[], "ok")).await;
    let (fetcher, base) = relaxed(&server);
    let recorder = gate(true);
    let fetcher = fetcher.connect_gate(recorder.clone());

    let body = fetcher.fetch(&format!("{base}/doc")).await;

    let seen = recorder.seen.lock().unwrap().clone();
    let held = *recorder.held.lock().unwrap();
    let loopback: IpAddr = "127.0.0.1".parse().unwrap();
    assert_eq!(
        (body, seen, held),
        (Ok(b"ok".to_vec()), vec![vec![loopback]], 0)
    );
}

#[tokio::test]
async fn a_refused_fetch_never_connects() {
    let mut server = tls_server(|_| response("200 OK", &[], "ok")).await;
    let (fetcher, base) = relaxed(&server);
    let fetcher = fetcher.connect_gate(gate(false));

    let result = fetcher.fetch(&format!("{base}/doc")).await;

    assert_eq!(
        result,
        Err(Error::Limited(
            "too many fetches to this address".to_owned()
        ))
    );
    assert!(server.seen.try_recv().is_err(), "the server was reached");
}

#[tokio::test]
async fn a_fetch_through_a_trusted_proxy_does_not_ask_the_gate() {
    let server = tls_server(|_| response("200 OK", &[], "ok")).await;
    let (proxy, _targets) = connect_proxy(server.addr).await;
    let proxy = format!("http://{proxy}");
    let vars = [
        ("FASTMCP_SSRF_TRUST_PROXY", "true"),
        ("HTTPS_PROXY", proxy.as_str()),
    ];
    let (fetcher, base, _) = proxied(&server, &vars);
    let recorder = gate(false);
    let fetcher = fetcher.connect_gate(recorder.clone());

    let body = fetcher.fetch(&format!("{base}/doc")).await;

    assert_eq!(
        (body, recorder.seen.lock().unwrap().len()),
        (Ok(b"ok".to_vec()), 0)
    );
}
