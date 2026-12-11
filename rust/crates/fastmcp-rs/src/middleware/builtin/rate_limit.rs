//! [`RateLimitingMiddleware`] and [`SlidingWindowRateLimitingMiddleware`].

use std::{
    collections::{HashMap, VecDeque},
    num::NonZeroU32,
    sync::{
        Arc, Mutex, PoisonError,
        atomic::{AtomicU64, Ordering},
    },
    time::Duration,
};

use governor::{
    Quota, RateLimiter,
    clock::{Clock, DefaultClock},
    middleware::NoOpMiddleware,
    state::keyed::DefaultKeyedStateStore,
};
use rmcp::model::{ErrorCode, ErrorData};
use tokio::time::Instant;

use crate::{
    ProtocolError,
    middleware::{Message, MessageNext, Middleware, Reply, RequestError},
};

/// How many requests pass between sweeps that drop limiters of idle clients.
const SWEEP_EVERY: u64 = 256;

/// The error for a request over the limit: JSON-RPC -32000, as Python's
/// `RateLimitError`.  Its message always reaches the client, whatever the
/// server's masking, because it is a JSON-RPC error.
fn limited(message: String) -> RequestError {
    RequestError::protocol(ProtocolError::from(ErrorData::new(
        ErrorCode(-32000),
        message,
        None,
    )))
}

type ClientId = Arc<dyn Fn(&Message) -> String + Send + Sync>;

fn client_id(id: Option<&ClientId>, message: &Message) -> String {
    id.map_or_else(|| "global".to_owned(), |id| id(message))
}

/// A limiter that answers whether one request from a key may run now.
pub(super) trait Gate: Send + Sync {
    fn allow(&self, key: &str) -> bool;
}

pub(super) type Keyed<C> =
    RateLimiter<String, DefaultKeyedStateStore<String>, C, NoOpMiddleware<<C as Clock>::Instant>>;

pub(super) struct TokenBuckets<C: Clock> {
    pub(super) limiter: Keyed<C>,
    pub(super) requests: AtomicU64,
}

impl<C: Clock + Send + Sync> Gate for TokenBuckets<C>
where
    C::Instant: Send + Sync,
{
    fn allow(&self, key: &str) -> bool {
        // A full bucket behaves like a new one, so dropping a client's state
        // once it has refilled loses nothing and bounds memory by the clients
        // seen within one refill time.
        if self.requests.fetch_add(1, Ordering::Relaxed) % SWEEP_EVERY == SWEEP_EVERY - 1 {
            self.limiter.retain_recent();
        }
        self.limiter.check_key(&key.to_owned()).is_ok()
    }
}

type MakeGate = Arc<dyn Fn(f64, u32) -> Box<dyn Gate> + Send + Sync>;

/// Refuses a request when its client has used up its token bucket: it holds
/// up to `burst` tokens, refills at `requests_per_second`, and spends one
/// per request.  It is Python `FastMCP`'s `RateLimitingMiddleware`, on the
/// `governor` crate.
///
/// Every request counts, `server/discover` included.  Notifications are
/// not requests and do not count.  A request over the limit fails with a
/// JSON-RPC error, -32000, "Rate limit exceeded for client: ID" (or "Global
/// rate limit exceeded").  The state of a client whose bucket has refilled
/// is dropped, so a server with many short-lived clients does not keep them
/// all.
pub struct RateLimitingMiddleware {
    rate: f64,
    make: MakeGate,
    gate: Box<dyn Gate>,
    client_id: Option<ClientId>,
    global: bool,
}

impl std::fmt::Debug for RateLimitingMiddleware {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("RateLimitingMiddleware")
            .field("rate", &self.rate)
            .field("global", &self.global)
            .finish_non_exhaustive()
    }
}

impl RateLimitingMiddleware {
    /// A limit of `requests_per_second`, with a burst of twice that, at
    /// least one, shared by every request until
    /// [`client_id`](Self::client_id) names clients.
    ///
    /// # Panics
    ///
    /// Panics when `requests_per_second` is not positive and finite, or is
    /// so small that its period does not fit a [`Duration`].
    pub fn new(requests_per_second: f64) -> Self {
        Self::with_clock(requests_per_second, DefaultClock::default())
    }

    /// [`new`](Self::new) on `clock`, so that a test sets the time.
    pub(super) fn with_clock<C>(requests_per_second: f64, clock: C) -> Self
    where
        C: Clock + Clone + Send + Sync + 'static,
        C::Instant: Send + Sync,
    {
        assert!(
            requests_per_second.is_finite()
                && Duration::try_from_secs_f64(1.0 / requests_per_second)
                    .is_ok_and(|period| !period.is_zero()),
            "requests_per_second must be positive and have a period between 1ns and the largest Duration"
        );
        let make: MakeGate = Arc::new(move |rate, burst| bucket(rate, burst, clock.clone()));
        let gate = make(requests_per_second, default_burst(requests_per_second));
        Self {
            rate: requests_per_second,
            make,
            gate,
            client_id: None,
            global: false,
        }
    }

    /// How many requests may arrive at once after a quiet period: the size
    /// of the bucket.  The default is twice the rate, at least one.
    ///
    /// # Panics
    ///
    /// Panics when `burst` is zero.
    #[must_use]
    pub fn burst(mut self, burst: u32) -> Self {
        assert!(burst > 0, "burst must be at least 1");
        self.gate = (self.make)(self.rate, burst);
        self
    }

    /// Names the client of a request, so that each client gets its own
    /// bucket.  Derive the ID from something the server has verified, such
    /// as the access token's [`subject`](crate::AccessToken::subject), the
    /// user, qualified by the issuer when the server accepts several.  Do
    /// not use the token's `client_id`: it names the application, so every
    /// user of one application shares a bucket.  Do not use a value the
    /// client chooses, such as a header or a `_meta` entry: a client could
    /// then take a fresh limit on every request.
    #[must_use]
    pub fn client_id(mut self, id: impl Fn(&Message) -> String + Send + Sync + 'static) -> Self {
        self.client_id = Some(Arc::new(id));
        self
    }

    /// Applies one bucket to every request and ignores
    /// [`client_id`](Self::client_id).
    #[must_use]
    pub fn global(mut self) -> Self {
        self.global = true;
        self
    }
}

/// A token bucket limiter of `rate` per second holding `burst` tokens.
/// The callers have checked that the period fits a `Duration` and that
/// `burst` is not zero.
#[expect(clippy::expect_used, reason = "the callers checked both values")]
fn bucket<C>(rate: f64, burst: u32, clock: C) -> Box<dyn Gate>
where
    C: Clock + Send + Sync + 'static,
    C::Instant: Send + Sync,
{
    let period = Duration::from_secs_f64(1.0 / rate);
    let quota = Quota::with_period(period)
        .expect("a period of at least 1ns")
        .allow_burst(NonZeroU32::new(burst).expect("a burst of at least 1"));
    Box::new(TokenBuckets {
        limiter: RateLimiter::new(quota, DefaultKeyedStateStore::default(), clock),
        requests: AtomicU64::new(0),
    })
}

/// Twice the rate, at least one.
pub(super) fn default_burst(rate: f64) -> u32 {
    // The cast saturates for a rate beyond u32::MAX / 2.
    #[expect(
        clippy::cast_possible_truncation,
        clippy::cast_sign_loss,
        reason = "a positive rate, saturating"
    )]
    let twice = (rate * 2.0) as u32;
    twice.max(1)
}

impl Middleware for RateLimitingMiddleware {
    async fn on_request(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        let id = if self.global {
            "global".to_owned()
        } else {
            client_id(self.client_id.as_ref(), &message)
        };
        if !self.gate.allow(&id) {
            return Err(limited(if self.global {
                "Global rate limit exceeded".to_owned()
            } else {
                format!("Rate limit exceeded for client: {id}")
            }));
        }
        next.run(message).await
    }
}

/// Refuses a request when its client has already made `max_requests` in the
/// last `window`.  It remembers when each request ran, so it limits more
/// exactly than [`RateLimitingMiddleware`] and keeps up to `max_requests`
/// times for each client.  It is Python `FastMCP`'s
/// `SlidingWindowRateLimitingMiddleware`.
///
/// A request over the limit fails with a JSON-RPC error, -32000, "Rate
/// limit exceeded: N requests per M minutes for client: ID".  A client with
/// no request in the last window is forgotten.
pub struct SlidingWindowRateLimitingMiddleware {
    max_requests: usize,
    window: Duration,
    client_id: Option<ClientId>,
    pub(super) clients: Mutex<Clients>,
    pub(super) requests: AtomicU64,
}

#[derive(Default)]
pub(super) struct Clients(pub(super) HashMap<String, VecDeque<Instant>>);

impl std::fmt::Debug for SlidingWindowRateLimitingMiddleware {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("SlidingWindowRateLimitingMiddleware")
            .field("max_requests", &self.max_requests)
            .field("window", &self.window)
            .finish_non_exhaustive()
    }
}

impl SlidingWindowRateLimitingMiddleware {
    /// A limit of `max_requests` in one minute, shared by every request
    /// until [`client_id`](Self::client_id) names clients.
    ///
    /// # Panics
    ///
    /// Panics when `max_requests` is zero.
    pub fn new(max_requests: usize) -> Self {
        assert!(max_requests > 0, "max_requests must be at least 1");
        Self {
            max_requests,
            window: Duration::from_secs(60),
            client_id: None,
            clients: Mutex::new(Clients::default()),
            requests: AtomicU64::new(0),
        }
    }

    /// The length of the window.  The default is one minute.
    ///
    /// # Panics
    ///
    /// Panics when `window` is zero.
    #[must_use]
    pub fn window(mut self, window: Duration) -> Self {
        assert!(!window.is_zero(), "window must not be zero");
        self.window = window;
        self
    }

    /// Names the client of a request, as [`RateLimitingMiddleware::client_id`] does.
    #[must_use]
    pub fn client_id(mut self, id: impl Fn(&Message) -> String + Send + Sync + 'static) -> Self {
        self.client_id = Some(Arc::new(id));
        self
    }

    pub(super) fn allow(&self, key: &str) -> bool {
        let now = Instant::now();
        let mut clients = self.clients.lock().unwrap_or_else(PoisonError::into_inner);
        if self.requests.fetch_add(1, Ordering::Relaxed) % SWEEP_EVERY == SWEEP_EVERY - 1 {
            clients.0.retain(|_, times| {
                times
                    .back()
                    .is_some_and(|last| now.duration_since(*last) <= self.window)
            });
        }
        let times = clients.0.entry(key.to_owned()).or_default();
        while times
            .front()
            .is_some_and(|first| now.duration_since(*first) > self.window)
        {
            times.pop_front();
        }
        if times.len() >= self.max_requests {
            return false;
        }
        times.push_back(now);
        true
    }
}

impl Middleware for SlidingWindowRateLimitingMiddleware {
    async fn on_request(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        let id = client_id(self.client_id.as_ref(), &message);
        if !self.allow(&id) {
            return Err(limited(format!(
                "Rate limit exceeded: {} requests per {} for client: {id}",
                self.max_requests,
                window_text(self.window)
            )));
        }
        next.run(message).await
    }
}

/// The window as the message names it: "1 minutes" when it is a whole
/// number of minutes, as Python writes it, and seconds otherwise.
pub(super) fn window_text(window: Duration) -> String {
    let secs = window.as_secs();
    if window.subsec_nanos() == 0 && secs.is_multiple_of(60) {
        format!("{} minutes", secs / 60)
    } else {
        format!("{} seconds", window.as_secs_f64())
    }
}
