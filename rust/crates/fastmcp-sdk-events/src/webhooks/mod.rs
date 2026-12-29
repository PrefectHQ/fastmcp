//! Webhook delivery: `events/subscribe`, `events/unsubscribe`, and signed
//! POSTs of each subscription's events, the port of Python `FastMCP`'s
//! `WebhookDelivery`.
//!
//! A client calls `events/subscribe` with an `https` callback URL and a
//! signing secret, and calls it again before the granted lease runs out.
//! The server keeps each subscription in a key-value store under that
//! lease, and a sender reads each subscription's events from its cursor
//! and POSTs them, signed, one at a time in order.  Subscriptions, cursors,
//! and delivery status all live in the store, so any replica can answer a
//! refresh and any replica can send.

mod canonical;
mod deliver;
mod post;
mod records;
mod sign;
mod subscribe;

use std::{sync::Arc, time::Duration};

use fastmcp::{
    CancellationToken,
    extension::Method,
    store::{AnyStore, Clock, MemoryStore, Store, SystemClock},
};
use tokio_util::task::TaskTracker;

pub(crate) use self::canonical::principal;
use self::deliver::Senders;
pub use self::sign::{
    SECRET_PREFIX, SUBSCRIPTION_ID_HEADER, TIMESTAMP_TOLERANCE, WEBHOOK_ID_HEADER,
    WEBHOOK_SIGNATURE_HEADER, WEBHOOK_TIMESTAMP_HEADER, WebhookVerificationError,
    new_webhook_secret, verify_webhook,
};
use crate::{BoxError, EventsExtension};

/// Offers webhook delivery on an [`EventsExtension`], as Python
/// `FastMCP`'s `WebhookDelivery` does: `events/subscribe` and
/// `events/unsubscribe`, and signed POSTs of each subscription's events.
/// Pass one to [`EventsBuilder::webhooks`](crate::EventsBuilder::webhooks).
///
/// Subscriptions require an authenticated client, since a subscription is
/// keyed by who asked; an anonymous one gets -32024.  Every subscribe,
/// refreshes included, reads the event type once as the caller, so a
/// reader or filter that refuses the caller refuses the subscribe.  During
/// delivery, readers and filters get a context whose
/// [`access_token`](fastmcp::Context::access_token) is the identity from
/// the latest subscribe, with an empty token, since the server does not
/// keep bearer tokens.  Before the first delivery to a URL, the server
/// POSTs a signed challenge that the receiver must echo.
///
/// Deliveries go only to `https` URLs whose host resolves to public
/// addresses, and connect only to an address that was checked.  The
/// sender works on at most 64 subscriptions at once, at most 4 of one
/// client's, and one at a time per subscription, so a slow receiver holds
/// up only its own subscription.
#[derive(Clone, Debug)]
#[must_use]
pub struct Webhooks {
    config: Config,
    senders: Arc<Senders>,
}

#[derive(Clone, Debug)]
struct Config {
    store: AnyStore,
    clock: Arc<dyn Clock>,
    min_ttl: Duration,
    max_ttl: Duration,
    interval: Duration,
    retry_window: Duration,
    sender: bool,
    allow_private: bool,
    roots: Vec<reqwest::Certificate>,
    timeout: Duration,
    max_per_client: usize,
    max_per_host: usize,
    sender_id: String,
}

impl Default for Webhooks {
    fn default() -> Self {
        Self::new()
    }
}

impl Webhooks {
    /// Webhook delivery with Python's defaults: subscriptions in memory,
    /// leases of one minute to one hour, a pass every five seconds, retries
    /// for ten minutes, five seconds per POST, 100 subscriptions per client,
    /// and 30 verification challenges per host per minute.
    pub fn new() -> Self {
        Self {
            config: Config {
                store: AnyStore::new(MemoryStore::new()),
                clock: Arc::new(SystemClock),
                min_ttl: Duration::from_secs(60),
                max_ttl: Duration::from_secs(3600),
                interval: Duration::from_secs(5),
                retry_window: Duration::from_secs(600),
                sender: true,
                allow_private: false,
                roots: Vec::new(),
                timeout: Duration::from_secs(5),
                max_per_client: 100,
                max_per_host: 30,
                sender_id: canonical::hex(&rand::random::<[u8; 8]>()),
            },
            senders: Arc::default(),
        }
    }

    /// Keeps subscriptions and their progress in `store` instead of in
    /// memory, which only one process sees.  Replicas of one server share
    /// a store. The store has no compare-and-swap or transactions across
    /// keys. Concurrent senders can duplicate deliveries, and a failed
    /// refresh can leave an index out of sync until the next refresh.
    pub fn store(mut self, store: impl Store) -> Self {
        self.config.store = AnyStore::new(store);
        self
    }

    /// Reads the time from `clock` instead of the system's, for leases,
    /// retries, and the times the store records.  Pass the same clock to
    /// the store, so its entries expire by the same time.
    pub fn clock(mut self, clock: impl Clock) -> Self {
        self.config.clock = Arc::new(clock);
        self
    }

    /// The shortest and the longest lease `events/subscribe` grants: a
    /// client's suggested `ttlMs` is raised to `min` and lowered to `max`,
    /// and a subscribe without one gets `max`.
    ///
    /// # Panics
    ///
    /// Panics when `min` is zero or exceeds `max`.
    pub fn leases(mut self, min: Duration, max: Duration) -> Self {
        assert!(
            !min.is_zero() && min <= max,
            "the shortest webhook lease must be positive and not exceed the longest"
        );
        self.config.min_ttl = min;
        self.config.max_ttl = max;
        self
    }

    /// How long the sender waits between passes.  An emit in the same
    /// process starts the next pass at once.  It is also the first retry's
    /// delay.
    ///
    /// # Panics
    ///
    /// Panics when `interval` is zero, which would run passes and retries
    /// back to back.
    pub fn send_interval(mut self, interval: Duration) -> Self {
        assert!(
            !interval.is_zero(),
            "the webhook send interval must be positive"
        );
        self.config.interval = interval;
        self
    }

    /// How long one event is retried before it is given up.
    pub fn retry_window(mut self, window: Duration) -> Self {
        self.config.retry_window = window;
        self
    }

    /// Stops the server running the sender with its lifespan, for a host
    /// where no process lives long enough to run it; call
    /// [`EventsExtension::deliver_webhooks`] on a schedule instead.
    pub fn without_sender(mut self) -> Self {
        self.config.sender = false;
        self
    }

    /// Lets deliveries reach loopback, private, and other non-public
    /// addresses.  Without it, a callback URL whose host resolves to any
    /// such address is refused, so a client cannot point the server at its
    /// own network.  URLs must still be `https`.
    pub fn allow_private_addresses(mut self) -> Self {
        self.config.allow_private = true;
        self
    }

    /// Trusts `root` as a certificate authority for deliveries, beside the
    /// system's, for example a private one.
    pub fn root_certificate(mut self, root: reqwest::Certificate) -> Self {
        self.config.roots.push(root);
        self
    }

    /// How long one POST may take in all, from resolving the host to
    /// reading the answer.
    pub fn timeout(mut self, timeout: Duration) -> Self {
        self.config.timeout = timeout;
        self
    }

    /// How many live subscriptions one client may hold; zero for no limit.
    /// Refreshing a subscription does not count again, and unsubscribing
    /// or letting one lapse frees its place.
    pub fn max_subscriptions_per_client(mut self, max: usize) -> Self {
        self.config.max_per_client = max;
        self
    }

    /// How many verification challenges the server POSTs to one host per
    /// minute, so that subscribing again and again cannot make it flood a
    /// URL that never agreed; zero for no limit.
    pub fn max_verifications_per_host(mut self, max: usize) -> Self {
        self.config.max_per_host = max;
        self
    }

    /// The methods webhook delivery serves.
    pub(crate) fn methods(&self, events: &EventsExtension) -> Vec<Method> {
        subscribe::methods(self, events)
    }

    /// Starts the sender, unless it is off, which stops when `cancel` is
    /// cancelled.  The deliveries it starts run on `tracker`, so stopping
    /// waits for them.
    pub(crate) fn start(
        &self,
        events: &EventsExtension,
        cancel: &CancellationToken,
        tracker: &TaskTracker,
    ) {
        if !self.config.sender {
            return;
        }
        let (webhooks, events, cancel) = (self.clone(), events.clone(), cancel.clone());
        let deliveries = tracker.clone();
        tracker.spawn(async move { webhooks.run(&events, &cancel, &deliveries).await });
    }
}

impl EventsExtension {
    /// Sends every webhook subscription the events it is owed, once, and
    /// returns when every delivery it started has finished.  The sender runs
    /// passes like this one with the server; call it on a schedule where
    /// [`Webhooks::without_sender`] is set.
    ///
    /// # Errors
    ///
    /// When the extension offers no webhook delivery or has not started,
    /// or the store fails.
    pub async fn deliver_webhooks(&self) -> Result<(), BoxError> {
        let webhooks = self
            .shared()
            .webhooks
            .as_ref()
            .ok_or("webhook delivery is not configured")?;
        self.subscriber_context(None, CancellationToken::new())
            .ok_or("the events extension has not started")?;
        let tracker = TaskTracker::new();
        let dispatched = webhooks
            .dispatch(self, &CancellationToken::new(), &tracker)
            .await;
        tracker.close();
        tracker.wait().await;
        dispatched
    }
}
