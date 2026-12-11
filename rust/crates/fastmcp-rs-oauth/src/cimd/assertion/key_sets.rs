//! The key sets that documents name in `jwks_uri`, fetched and cached by
//! URL alone, so that neither the client, the token endpoint, nor the
//! assertion's algorithm makes a second copy, and a request that names a
//! new algorithm or another document with the same `jwks_uri` starts no
//! fetch.
//!
//! A key set is fetched with the transport documents use, so the same
//! per-address limit applies, and takes its place among the document
//! fetches in [`FetchSlots`], so the same limits in all and per registrable
//! domain count both.
//! A fetch is not a task of its own: it runs while at least one request
//! waits for it, and every request for the same URL waits on the same
//! fetch.  When the last request hangs up the fetch is dropped, its
//! connection closed and its place in the limits given back, so a client
//! that hangs up at once holds nothing.

use std::{
    collections::HashMap,
    sync::{Arc, Mutex, MutexGuard, PoisonError},
    time::Duration,
};

use futures::{
    FutureExt as _,
    future::{BoxFuture, Shared, WeakShared},
};
use http::HeaderMap;
use serde_json::{Map, Value};

use crate::cimd::{
    clock::Clock,
    fetcher::Transport,
    limits::{FetchSlot, FetchSlots, Limits, registrable_domain},
};

/// How long fetched keys serve assertions before the set is fetched
/// again, as in `fastmcp_auth`'s JWKS cache and Python's.
const TTL: f64 = 3600.0;

/// How long after a fetch ends, failed or not, before an assertion whose
/// key the set lacks may fetch it again, as in `fastmcp_auth` and Python.
const REFRESH_INTERVAL: f64 = 30.0;

/// The most key sets kept.  When one more arrives, the one used least
/// recently is dropped.
pub(super) const MAX_KEY_SETS: usize = 100;

/// The answer to an assertion whose key is not cached while the last fetch
/// is less than [`REFRESH_INTERVAL`] ago.
const WAIT: &str = "no matching fresh JWKS key; refresh available shortly";

/// The type of key an algorithm verifies with.  A key of the other type is
/// passed over, as `fastmcp_auth` skips it, so the algorithm only filters
/// the cached set and is not part of its key.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum Family {
    Rsa,
    Ec,
}

impl Family {
    /// The family of one of the assertion algorithms.
    pub(super) fn of(algorithm: &str) -> Self {
        if algorithm.starts_with("ES") {
            Self::Ec
        } else {
            Self::Rsa
        }
    }

    fn kty(self) -> &'static str {
        match self {
            Self::Rsa => "RSA",
            Self::Ec => "EC",
        }
    }
}

type Keys = Arc<[Map<String, Value>]>;
type Outcome = Result<Keys, String>;
type Fetch = Shared<BoxFuture<'static, Outcome>>;

/// Fetches and caches key sets; clones share them.
#[derive(Clone, Debug)]
pub(in crate::cimd) struct KeySets(Arc<Inner>);

#[derive(Debug)]
struct Inner {
    transport: Arc<dyn Transport>,
    clock: Clock,
    timeout: Duration,
    limits: Limits,
    /// The places of the fetches running, shared with the manager's
    /// document fetches.
    slots: FetchSlots,
    state: Mutex<State>,
}

#[derive(Debug, Default)]
struct State {
    sets: HashMap<String, Cached>,
    /// The fetches running, by URL, each with its number.  Only requests
    /// that wait on a fetch keep it alive; this map does not.
    running: HashMap<String, (u64, WeakShared<BoxFuture<'static, Outcome>>)>,
    next_fetch: u64,
    /// Counts lookups, so that the set used least recently is known.
    uses: u64,
}

#[derive(Debug)]
struct Cached {
    keys: Keys,
    /// When the keys were fetched, or `None` when no fetch has succeeded.
    fetched_at: Option<f64>,
    /// When the last fetch started or ended.  A fetch counts as tried when
    /// it starts, so one that its callers hung up on still holds off the
    /// next for the refresh interval.
    tried_at: f64,
    /// The lookup that last used the set.
    used: u64,
}

/// A fetch's place in the limits, given back when the fetch ends or is
/// dropped.
struct Slot {
    inner: Arc<Inner>,
    url: String,
    number: u64,
    _place: FetchSlot,
}

impl Drop for Slot {
    fn drop(&mut self) {
        let mut state = self.inner.lock();
        // A fetch that every request gave up on leaves its entry, which a
        // later fetch of the URL may have replaced already.
        if state
            .running
            .get(&self.url)
            .is_some_and(|(number, _)| *number == self.number)
        {
            state.running.remove(&self.url);
        }
    }
}

impl KeySets {
    pub(in crate::cimd) fn new(
        transport: Arc<dyn Transport>,
        clock: Clock,
        timeout: Duration,
        limits: Limits,
        slots: FetchSlots,
    ) -> Self {
        Self(Arc::new(Inner {
            transport,
            clock,
            timeout,
            limits,
            slots,
            state: Mutex::default(),
        }))
    }

    /// The key of `family` in the set at `url` that `kid` names, or for an
    /// empty `kid` the only key of that family, fetching the set when it
    /// is not cached, is older than an hour, or lacks the key.
    ///
    /// # Errors
    ///
    /// Why there is no key, which may quote the key set's server, so it is
    /// only logged.
    pub(super) async fn key(
        &self,
        url: &str,
        kid: &str,
        family: Family,
    ) -> Result<Map<String, Value>, String> {
        let fetch = {
            let mut state = self.0.lock();
            let now = self.0.clock.now();
            state.uses += 1;
            let uses = state.uses;
            let mut tried_at = None;
            if let Some(cached) = state.sets.get_mut(url) {
                cached.used = uses;
                let fresh = cached.fetched_at.is_some_and(|at| now - at < TTL);
                if let Some(key) = lookup(&cached.keys, kid, family).filter(|_| fresh) {
                    return Ok(key.clone());
                }
                tried_at = Some(cached.tried_at);
            }
            let running = state.running.get(url).and_then(|(_, f)| f.upgrade());
            match running {
                Some(fetch) => fetch,
                None if tried_at.is_some_and(|at| now - at < REFRESH_INTERVAL) => {
                    return Err(WAIT.to_owned());
                }
                None => self.start(&mut state, url, now)?,
            }
        };
        let keys = fetch.await?;
        lookup(&keys, kid, family)
            .cloned()
            .ok_or_else(|| missing(&keys, kid, family))
    }

    /// Starts a fetch of `url` at `now` when the limits allow one more,
    /// and records it as tried.
    fn start(&self, state: &mut State, url: &str, now: f64) -> Result<Fetch, String> {
        // A key set fetch is never a refresh of a cached document, so it
        // stays out of the places kept for those.
        let domain = registrable_domain(url);
        let place = self
            .0
            .slots
            .take(&self.0.limits, &domain, false, "key sets")?;
        let used = state.uses;
        state
            .sets
            .entry(url.to_owned())
            .or_insert_with(|| Cached {
                keys: Arc::new([]),
                fetched_at: None,
                tried_at: now,
                used,
            })
            .tried_at = now;
        keep_at_most_max(state);
        state.next_fetch += 1;
        let number = state.next_fetch;
        let slot = Slot {
            inner: self.0.clone(),
            url: url.to_owned(),
            number,
            _place: place,
        };
        let inner = self.0.clone();
        let fetch = async move {
            let outcome = inner.download(&slot.url).await;
            inner.finish(&slot, &outcome);
            outcome
        }
        .boxed()
        .shared();
        let weak = fetch.downgrade();
        state
            .running
            .extend(weak.map(|weak| (url.to_owned(), (number, weak))));
        Ok(fetch)
    }

    #[cfg(test)]
    fn running(&self) -> usize {
        self.0.slots.running()
    }

    #[cfg(test)]
    fn inflight(&self) -> usize {
        self.0.lock().running.len()
    }

    #[cfg(test)]
    fn cached(&self) -> usize {
        self.0.lock().sets.len()
    }

    #[cfg(test)]
    fn is_cached(&self, url: &str) -> bool {
        self.0.lock().sets.contains_key(url)
    }
}

impl Inner {
    fn lock(&self) -> MutexGuard<'_, State> {
        // Each change to the state is complete before anything that can
        // panic, so it is consistent whatever panicked while it was held.
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Fetches the set at `url` and returns its keys that are objects.
    async fn download(&self, url: &str) -> Outcome {
        let fetched = tokio::time::timeout(
            self.timeout,
            self.transport.get(url, &HeaderMap::new(), &[200]),
        )
        .await;
        let response = match fetched {
            Ok(Ok(response)) if response.status == 200 => response,
            Ok(Ok(response)) => {
                return Err(format!("failed to fetch JWKS: HTTP {}", response.status));
            }
            Ok(Err(error)) => return Err(format!("failed to fetch JWKS: {error}")),
            Err(_) => {
                let timeout = self.timeout;
                return Err(format!(
                    "failed to fetch JWKS: no answer within {timeout:?} from {url}"
                ));
            }
        };
        let document: Value = serde_json::from_slice(&response.body)
            .map_err(|error| format!("invalid JWKS JSON: {error}"))?;
        let Value::Object(document) = document else {
            return Err("failed to process JWKS: the document is not an object".to_owned());
        };
        let keys = match document.get("keys") {
            Some(Value::Array(keys)) => keys.as_slice(),
            None => &[],
            Some(_) => return Err("failed to process JWKS: keys is not a list".to_owned()),
        };
        Ok(keys.iter().filter_map(Value::as_object).cloned().collect())
    }

    /// Records the end of a fetch: the keys it found replace the cached
    /// ones, and a failure keeps them.
    fn finish(&self, slot: &Slot, outcome: &Outcome) {
        let now = self.clock.now();
        let mut state = self.lock();
        state.running.remove(&slot.url);
        let uses = state.uses;
        let cached = state.sets.entry(slot.url.clone()).or_insert(Cached {
            keys: Arc::new([]),
            fetched_at: None,
            tried_at: now,
            used: uses,
        });
        cached.tried_at = now;
        if let Ok(keys) = outcome {
            cached.keys = keys.clone();
            cached.fetched_at = Some(now);
        }
        keep_at_most_max(&mut state);
    }
}

/// Drops the key set used least recently while more than [`MAX_KEY_SETS`]
/// are kept.
fn keep_at_most_max(state: &mut State) {
    if state.sets.len() > MAX_KEY_SETS {
        let oldest = state
            .sets
            .iter()
            .min_by_key(|(_, cached)| cached.used)
            .map(|(url, _)| url.clone());
        state.sets.remove(&oldest.unwrap_or_default());
    }
}

/// The key of `family` that `kid` names, or for an empty `kid` the only
/// key of that family.
fn lookup<'a>(
    keys: &'a [Map<String, Value>],
    kid: &str,
    family: Family,
) -> Option<&'a Map<String, Value>> {
    let mut usable = keys
        .iter()
        .filter(|key| key.get("kty").and_then(Value::as_str) == Some(family.kty()));
    if !kid.is_empty() {
        return usable.find(|key| key.get("kid").and_then(Value::as_str) == Some(kid));
    }
    let only = usable.next();
    only.filter(|_| usable.next().is_none())
}

/// Why a fetched set has no key for the token, in `fastmcp_auth`'s words.
fn missing(keys: &[Map<String, Value>], kid: &str, family: Family) -> String {
    let usable = keys
        .iter()
        .filter(|key| key.get("kty").and_then(Value::as_str) == Some(family.kty()))
        .count();
    if !kid.is_empty() {
        format!("key ID {kid:?} not found in JWKS")
    } else if usable > 1 {
        "multiple keys in JWKS but no key ID (kid) in token".to_owned()
    } else {
        "no keys found in JWKS".to_owned()
    }
}

#[cfg(test)]
mod tests;
