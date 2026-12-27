//! The JSON Web Key Set cache of a [`JwtVerifier`](crate::JwtVerifier),
//! with Python `FastMCP`'s refresh rules.

use std::{
    collections::HashMap,
    sync::{Arc, MutexGuard, PoisonError},
    time::Duration,
};

use jsonwebtoken::DecodingKey;
use serde_json::Value;
use tokio::{sync::watch, time::Instant};

use crate::{
    error_text,
    keys::{JwkType, jwk_key},
    ssrf,
};

/// How long fetched keys serve tokens before the set is fetched again.
const TTL: Duration = Duration::from_hours(1);

/// The cap on a JWKS body that the SSRF-safe fetcher reads, as Python's.
pub(crate) const MAX_SSRF_SIZE: usize = 64 << 10;

/// The cap on any other JWKS body, a guard against a misbehaving endpoint,
/// high enough for any real key set.
const MAX_SIZE: usize = 1 << 20;

/// The cache key of a key without a `kid`, which a token may name, as in
/// Python.
const DEFAULT_KID: &str = "_default";

/// How the cache fetches the set.
#[derive(Debug, Clone)]
pub(crate) enum Fetch {
    /// With a client the application gave, or one that follows no
    /// redirects, within the timeout whatever the client's own.
    Client(reqwest::Client, Duration),
    /// Through the SSRF-safe fetcher, which has its own timeouts.
    Ssrf(ssrf::Fetcher),
}

impl Fetch {
    async fn get(&self, uri: &str) -> Result<Vec<u8>, String> {
        match self {
            Self::Ssrf(fetcher) => fetcher.fetch(uri).await.map_err(error_text),
            Self::Client(client, timeout) => get(client, uri, *timeout).await,
        }
    }
}

/// Fetches `uri` and returns its body when the status is 2xx, reading at
/// most [`MAX_SIZE`] bytes.  It gives up after `timeout` whatever the
/// client's own timeouts, because a client an application gives, such as
/// `reqwest::Client::new()`, may have none, and a fetch that never ends
/// would hold every token that waits for it.
pub(crate) async fn get(
    client: &reqwest::Client,
    uri: &str,
    timeout: Duration,
) -> Result<Vec<u8>, String> {
    let fetched = tokio::time::timeout(timeout, read(client, uri)).await;
    fetched.unwrap_or_else(|_| Err(format!("no answer within {timeout:?} fetching {uri}")))
}

async fn read(client: &reqwest::Client, uri: &str) -> Result<Vec<u8>, String> {
    let mut response = client.get(uri).send().await.map_err(error_text)?;
    let status = response.status();
    if !status.is_success() {
        return Err(format!("HTTP {} fetching {uri}", status.as_u16()));
    }
    let mut body = Vec::new();
    while let Some(chunk) = response.chunk().await.map_err(error_text)? {
        body.extend_from_slice(&chunk);
        if body.len() > MAX_SIZE {
            return Err(format!("the JWKS at {uri} is larger than {MAX_SIZE} bytes"));
        }
    }
    Ok(body)
}

/// The keys of a JWKS with Python's rules: a set serves for an hour, a
/// token whose key is not cached fetches the whole set again, and fetches,
/// failed ones included, are at least the refresh interval apart.  A
/// fetched set replaces the cached one.
#[derive(Debug)]
pub(crate) struct JwksCache {
    shared: Arc<Shared>,
}

#[derive(Debug)]
struct Shared {
    uri: String,
    jwk_type: JwkType,
    interval: Duration,
    fetch: Fetch,
    /// Held only to read or change the state, never across a fetch, so a
    /// token whose key is cached never waits for a refresh.
    state: std::sync::Mutex<State>,
}

#[derive(Debug, Default)]
struct State {
    keys: HashMap<String, DecodingKey>,
    /// The key IDs of the keys the last fetch skipped, each with whether it
    /// was a nonempty string.
    skipped: HashMap<String, bool>,
    fetched_at: Option<Instant>,
    attempted_at: Option<Instant>,
    /// Why the last refresh failed, or `None` when it succeeded.
    error: Option<String>,
    /// The end of the refresh that is running, which tokens wait on.
    refresh: Option<watch::Receiver<bool>>,
}

const WAIT: &str = "no matching fresh JWKS key; refresh available shortly";

impl JwksCache {
    pub(crate) fn new(uri: String, jwk_type: JwkType, interval: Duration, fetch: Fetch) -> Self {
        let shared = Shared {
            uri,
            jwk_type,
            interval,
            fetch,
            state: std::sync::Mutex::default(),
        };
        Self {
            shared: Arc::new(shared),
        }
    }

    pub(crate) fn uri(&self) -> &str {
        &self.shared.uri
    }

    /// The key for a token whose header names `kid`: the key with that
    /// `kid`, or for a `kid` that is empty or missing, the only key in the
    /// set.
    ///
    /// One refresh runs at a time, as its own task, so a client that hangs
    /// up during the fetch neither cancels it nor spends the refresh
    /// interval on a fetch that never finished.  Every token that needs it
    /// waits on a channel for its end, so a token whose client hangs up
    /// leaves nothing behind, however many arrive during a slow fetch.
    pub(crate) async fn key(&self, kid: &str) -> Result<DecodingKey, String> {
        let mut finished = {
            let mut state = self.shared.lock();
            if let Some(key) = state.fresh(kid) {
                return Ok(key.clone());
            }
            if let Some(running) = &state.refresh {
                running.clone()
            } else if state
                .attempted_at
                .is_some_and(|at| at.elapsed() < self.shared.interval)
            {
                return Err(WAIT.to_owned());
            } else {
                let (done, finished) = watch::channel(false);
                state.refresh = Some(finished.clone());
                state.attempted_at = Some(Instant::now());
                tokio::spawn(self.shared.clone().refresh(done));
                finished
            }
        };
        // The refresh ends with true, or drops the sender if it panics;
        // either way the state says what it found.
        drop(finished.wait_for(|done| *done).await);
        self.shared.lock().outcome(kid)
    }
}

/// Clears the running refresh when the refresh task ends, a panic
/// included, so a later token can start another.
struct Running(Arc<Shared>);

impl Drop for Running {
    fn drop(&mut self) {
        self.0.lock().refresh = None;
    }
}

impl Shared {
    fn lock(&self) -> MutexGuard<'_, State> {
        // Each change to the state is one assignment, so it is consistent
        // whatever panicked while it was held.
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Fetches the set and tells the tokens waiting for it.
    async fn refresh(self: Arc<Self>, done: watch::Sender<bool>) {
        let running = Running(self.clone());
        let error = self.load().await.err();
        self.lock().error = error;
        drop(running);
        done.send_replace(true);
    }

    /// Fetches the set and replaces the cached keys with the usable ones.
    /// A key of another type than the algorithm's, or one that is not
    /// valid, is skipped, as RFC 7517 section 5 says, so one unusual key
    /// does not refuse every token.  A failure keeps the cached keys.
    async fn load(&self) -> Result<(), String> {
        let body = self.fetch.get(&self.uri).await;
        let body = body.map_err(|e| format!("failed to fetch JWKS: {e}"))?;
        let document: Value =
            serde_json::from_slice(&body).map_err(|e| format!("invalid JWKS JSON: {e}"))?;
        let mut keys = HashMap::new();
        let mut skipped = HashMap::new();
        for entry in entries(&document)? {
            let Value::Object(raw) = entry else { continue };
            // Python files a skipped key under its kid, which fails the
            // whole set for a kid it cannot hash: a list or an object that
            // is not empty.
            match raw.get("kid") {
                Some(Value::Array(items)) if !items.is_empty() => {
                    return Err("failed to process JWKS: a key's kid is a list".to_owned());
                }
                Some(Value::Object(members)) if !members.is_empty() => {
                    return Err("failed to process JWKS: a key's kid is an object".to_owned());
                }
                _ => {}
            }
            let name = raw.get("kid").and_then(Value::as_str).unwrap_or_default();
            match jwk_key(raw, self.jwk_type) {
                Err(reason) => {
                    tracing::debug!(kid = name, %reason, "skipped a JWKS key");
                    skipped.insert(name.to_owned(), !name.is_empty());
                }
                Ok(key) if name.is_empty() => drop(keys.insert(DEFAULT_KID.to_owned(), key)),
                Ok(key) => drop(keys.insert(name.to_owned(), key)),
            }
        }
        let mut state = self.lock();
        state.keys = keys;
        state.skipped = skipped;
        state.fetched_at = Some(Instant::now());
        Ok(())
    }
}

impl State {
    /// The key for `kid` when the set is fresh and holds it.
    fn fresh(&self, kid: &str) -> Option<&DecodingKey> {
        let fresh = self.fetched_at.is_some_and(|at| at.elapsed() < TTL);
        fresh.then(|| self.lookup(kid)).flatten()
    }

    fn lookup(&self, kid: &str) -> Option<&DecodingKey> {
        if !kid.is_empty() {
            return self.keys.get(kid);
        }
        let mut keys = self.keys.values();
        keys.next().filter(|_| self.keys.len() == 1)
    }

    /// The key for `kid` after a refresh, or why there is none, in the
    /// words of the Go port.
    fn outcome(&self, kid: &str) -> Result<DecodingKey, String> {
        if let Some(error) = &self.error {
            return Err(error.clone());
        }
        if let Some(key) = self.lookup(kid) {
            return Ok(key.clone());
        }
        Err(if self.skipped.get(kid) == Some(&true) {
            format!("key ID {kid:?} found in JWKS but its key type is unsupported")
        } else if !kid.is_empty() {
            format!("key ID {kid:?} not found in JWKS")
        } else if self.keys.len() > 1 {
            "multiple keys in JWKS but no key ID (kid) in token".to_owned()
        } else {
            "no keys found in JWKS".to_owned()
        })
    }
}

/// The `keys` member of a JWKS document as Python iterates it: missing is
/// empty, a string or an object holds no usable key, and anything else, or
/// a document that is not an object, is an error that keeps the cached
/// keys.
fn entries(document: &Value) -> Result<&[Value], String> {
    let Value::Object(document) = document else {
        return Err("failed to process JWKS: the document is not an object".to_owned());
    };
    match document.get("keys") {
        Some(Value::Array(keys)) => Ok(keys),
        None | Some(Value::String(_) | Value::Object(_)) => Ok(&[]),
        Some(_) => Err("failed to process JWKS: keys is not a list".to_owned()),
    }
}
