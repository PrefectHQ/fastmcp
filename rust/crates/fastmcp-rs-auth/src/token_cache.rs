//! The cache of successful verifications that an
//! [`IntrospectionTokenVerifier`](crate::IntrospectionTokenVerifier) keeps.

use std::{
    collections::{HashMap, VecDeque},
    sync::Mutex,
    time::Duration,
};

use fastmcp::AccessToken;
use sha2::{Digest, Sha256};
use tokio::time::Instant;

/// The default cap on cached verifications, Python's.
pub(crate) const DEFAULT_MAX_SIZE: usize = 10_000;

/// The least time between two sweeps of expired entries, so a busy cache
/// does not sweep on every store.
const SWEEP_INTERVAL: Duration = Duration::from_mins(1);

/// The longest time an entry lives, a year, which no token outlives in
/// practice.
const MAX_TTL: Duration = Duration::from_hours(24 * 365);

type Key = [u8; 32];

/// Successful verifications, kept with Python `FastMCP`'s `TokenCache`
/// rules: an entry lives for the TTL or until its token expires, whichever
/// is sooner; tokens are keyed by their SHA-256, so the cache holds no
/// token in the clear as a key; and a full cache drops expired entries,
/// then the oldest.  A failure is never cached, so a passing outage does
/// not keep refusing a good token.
#[derive(Debug)]
pub struct TokenCache {
    ttl: Duration,
    max_size: usize,
    state: Mutex<State>,
}

#[derive(Debug)]
struct State {
    entries: HashMap<Key, (AccessToken, Instant)>,
    order: VecDeque<Key>,
    last_sweep: Instant,
}

impl TokenCache {
    /// A cache that holds entries for `ttl`, at most `max_size` of them.
    /// A zero size selects the default of 10,000 entries. The TTL is
    /// capped at one year. Use one cache per verifier so that a cached
    /// decision cannot cross between providers or scope policies.
    pub fn new(ttl: Duration, max_size: usize) -> Self {
        Self {
            ttl: ttl.min(MAX_TTL),
            max_size: if max_size == 0 {
                DEFAULT_MAX_SIZE
            } else {
                max_size
            },
            state: Mutex::new(State {
                entries: HashMap::new(),
                order: VecDeque::new(),
                last_sweep: Instant::now(),
            }),
        }
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, State> {
        // The state stays consistent whatever panicked while it was held:
        // each change is one insert or remove.
        self.state
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    /// The cached verification of `token`.
    pub fn get(&self, token: &str) -> Option<AccessToken> {
        let key = key(token);
        let mut state = self.lock();
        let (cached, expires) = state.entries.get(&key)?;
        if *expires > Instant::now() {
            return Some(cached.clone());
        }
        state.remove(&key);
        None
    }

    /// Remember a successful verification until the TTL or token expiry.
    pub fn remember(&self, verified: &AccessToken) {
        self.set(&verified.token, verified, crate::jwt::now());
    }

    /// Caches a successful verification of `token`, which `expires_at`, in
    /// seconds since the epoch, may cut short.
    pub(crate) fn set(&self, token: &str, verified: &AccessToken, now_epoch: f64) {
        let key = key(token);
        let now = Instant::now();
        let mut lifetime = self.ttl;
        if let Some(expires_at) = verified.expires_at {
            #[expect(
                clippy::cast_precision_loss,
                reason = "a time in seconds fits in an f64"
            )]
            let left = (expires_at as f64 - now_epoch).max(0.0);
            lifetime = lifetime.min(Duration::from_secs_f64(left));
        }
        let mut state = self.lock();
        if lifetime.is_zero() {
            state.remove(&key);
            return;
        }
        if now.duration_since(state.last_sweep) > SWEEP_INTERVAL {
            state.sweep(now);
            state.last_sweep = now;
        }
        if !state.entries.contains_key(&key) {
            if state.entries.len() >= self.max_size {
                state.sweep(now);
            }
            if state.entries.len() >= self.max_size
                && let Some(oldest) = state.order.front().copied()
            {
                state.remove(&oldest);
            }
            state.order.push_back(key);
        }
        state
            .entries
            .insert(key, (verified.clone(), now + lifetime));
    }
}

impl State {
    fn sweep(&mut self, now: Instant) {
        self.entries.retain(|_, (_, expires)| *expires > now);
        self.order.retain(|key| self.entries.contains_key(key));
    }

    /// Removes an entry that is in the cache.
    fn remove(&mut self, key: &Key) {
        self.entries.remove(key);
        self.order.retain(|k| k != key);
    }
}

fn key(token: &str) -> Key {
    Sha256::digest(token.as_bytes()).into()
}

#[cfg(test)]
mod tests {
    use std::time::Duration;

    use fastmcp::AccessToken;

    use super::TokenCache;

    const NOW: f64 = 1_000_000.0;

    fn token(name: &str, expires_at: Option<i64>) -> AccessToken {
        let mut token = AccessToken::new(name, "client", []);
        token.expires_at = expires_at;
        token
    }

    #[tokio::test(start_paused = true)]
    async fn an_entry_lives_for_the_ttl() {
        let cache = TokenCache::new(Duration::from_secs(60), 10);
        cache.set("a", &token("a", None), NOW);
        tokio::time::advance(Duration::from_secs(59)).await;
        assert_eq!(cache.get("a").map(|t| t.token), Some("a".to_owned()));
        tokio::time::advance(Duration::from_secs(1)).await;
        assert_eq!(cache.get("a"), None);
    }

    #[tokio::test(start_paused = true)]
    async fn an_entry_lives_no_longer_than_its_token() {
        let cache = TokenCache::new(Duration::from_secs(60), 10);
        cache.set("a", &token("a", Some(1_000_010)), NOW);
        tokio::time::advance(Duration::from_secs(10)).await;
        assert_eq!(cache.get("a"), None);
    }

    #[tokio::test(start_paused = true)]
    async fn an_expired_token_is_not_cached_and_drops_its_entry() {
        let cache = TokenCache::new(Duration::from_secs(60), 10);
        cache.set("a", &token("a", None), NOW);
        cache.set("a", &token("a", Some(999_999)), NOW);
        assert_eq!(cache.get("a"), None);
    }

    #[tokio::test(start_paused = true)]
    async fn a_full_cache_drops_expired_entries_then_the_oldest() {
        let cache = TokenCache::new(Duration::from_secs(60), 2);
        cache.set("short", &token("short", Some(1_000_001)), NOW);
        cache.set("a", &token("a", None), NOW);
        tokio::time::advance(Duration::from_secs(2)).await;
        cache.set("b", &token("b", None), NOW + 2.0);
        cache.set("c", &token("c", None), NOW + 2.0);
        let cached = ["a", "b", "c"].map(|name| cache.get(name).is_some());
        assert_eq!(cached, [false, true, true]);
    }

    #[tokio::test(start_paused = true)]
    async fn a_store_after_a_minute_sweeps_expired_entries() {
        let cache = TokenCache::new(Duration::from_secs(30), 10);
        cache.set("a", &token("a", None), NOW);
        tokio::time::advance(Duration::from_secs(61)).await;
        cache.set("b", &token("b", None), NOW + 61.0);
        cache.set("b", &token("b", None), NOW + 61.0);
        assert_eq!(cache.lock().order.len(), 1);
    }

    #[tokio::test(start_paused = true)]
    async fn a_sweep_keeps_the_order_of_live_entries() {
        let cache = TokenCache::new(Duration::from_secs(60), 4);
        cache.set("short", &token("short", Some(1_000_001)), NOW);
        cache.set("old", &token("old", None), NOW);
        cache.set("brief", &token("brief", Some(1_000_002)), NOW);
        cache.set("new", &token("new", None), NOW);
        tokio::time::advance(Duration::from_secs(3)).await;
        cache.set("a", &token("a", None), NOW + 3.0);
        cache.set("b", &token("b", None), NOW + 3.0);
        assert!(cache.get("old").is_some());
        cache.set("c", &token("c", None), NOW + 3.0);
        let live =
            ["short", "brief", "old", "new", "a", "b", "c"].map(|name| cache.get(name).is_some());
        assert_eq!(live, [false, false, false, true, true, true, true]);
    }
}
