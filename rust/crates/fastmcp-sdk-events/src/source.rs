//! Sources: long-lived readers of an outside stream that the extension
//! runs, the port of Python `FastMCP`'s `source.py`.
//!
//! A source connects to something outside the server that pushes events
//! and keeps no history a reader could serve from a cursor, such as a
//! firehose, a queue, or an upstream's websocket, and emits what it hears.
//! The extension runs each source once, restarts it when it fails or
//! returns, and hands it back the position it last saved.  Processes that
//! share a log hold a lease on each source through it, so one of them at a
//! time runs it.

use std::{sync::Arc, time::Duration};

use fastmcp::CancellationToken;
use futures::future::BoxFuture;
use tokio::time::{Instant, sleep, sleep_until, timeout_at};

use crate::{BoxError, log::SharedLog};

/// A source that ran this long before it stopped was healthy, so its
/// backoff starts from the beginning again.
const HEALTHY: Duration = Duration::from_secs(60);
/// How long a lease on a source lasts without renewal.  The holder renews
/// it a third of the way in; the others check for a lapse as often.
const LEASE: Duration = Duration::from_secs(30);
const FIRST_BACKOFF: Duration = Duration::from_secs(1);
const MAX_BACKOFF: Duration = Duration::from_secs(60);

pub(crate) type SourceFn =
    Arc<dyn Fn(EventFeed) -> BoxFuture<'static, Result<(), BoxError>> + Send + Sync>;

#[derive(Clone)]
pub(crate) struct Source {
    pub(crate) name: String,
    pub(crate) run: SourceFn,
}

/// Where a source keeps its place upstream.
///
/// [`position`](Self::position) is the last position the source saved,
/// `None` the first time it runs.  Pass it upstream to resume from there,
/// emit each event, then [`save_position`](Self::save_position) the
/// upstream's position after it.  A source that does is at-least-once
/// across restarts and deploys, and clients drop the events it repeats by
/// their IDs.
pub struct EventFeed {
    name: String,
    position: Option<String>,
    log: SharedLog,
}

impl std::fmt::Debug for EventFeed {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("EventFeed")
            .field("name", &self.name)
            .field("position", &self.position)
            .finish_non_exhaustive()
    }
}

impl EventFeed {
    /// The source's name.
    pub fn name(&self) -> &str {
        &self.name
    }

    /// The upstream position the source last saved, if any.
    pub fn position(&self) -> Option<&str> {
        self.position.as_deref()
    }

    /// Remembers where the source is upstream.  Save after the events
    /// before it are emitted, and during quiet stretches too, if the
    /// upstream gives a position without an event, so a restart does not
    /// resume from one the upstream no longer keeps.
    ///
    /// # Errors
    ///
    /// The log's error.
    pub async fn save_position(&mut self, position: impl Into<String>) -> Result<(), BoxError> {
        let position = position.into();
        self.log.save_source_position(&self.name, &position).await?;
        self.position = Some(position);
        Ok(())
    }
}

/// Runs `source` while this process holds its lease, until `cancel`.
pub(crate) async fn supervise(log: SharedLog, source: Source, cancel: CancellationToken) {
    let holder = crate::wire::new_event_id();
    let run = async {
        let mut backoff = FIRST_BACKOFF;
        loop {
            let asked = Instant::now();
            if !hold(&log, &source.name, &holder, asked + LEASE).await {
                sleep(LEASE / 3).await;
                continue;
            }
            let started = Instant::now();
            run_once(&log, &source, &holder, asked + LEASE).await;
            if started.elapsed() >= HEALTHY {
                backoff = FIRST_BACKOFF;
            }
            sleep(backoff).await;
            backoff = (backoff * 2).min(MAX_BACKOFF);
        }
    };
    tokio::select! {
        () = run => {}
        () = cancel.cancelled() => {}
    }
}

/// Takes or renews the lease on `name`.  Counts it as not held when the
/// log fails, or cannot answer before `deadline`, when a lease held now
/// would lapse anyway.
async fn hold(log: &SharedLog, name: &str, holder: &str, deadline: Instant) -> bool {
    match timeout_at(deadline, log.hold_source(name, holder, LEASE)).await {
        Ok(Ok(held)) => held,
        Ok(Err(error)) => {
            tracing::error!(source = name, %error, "could not hold the lease on an event source");
            false
        }
        Err(_) => false,
    }
}

/// Runs `source` once, renewing its lease, until it stops or the lease is
/// lost.  `expires` is when the lease lapses unless renewed, counted from
/// just before the request that took it.  A renewal that cannot finish by
/// then stops the source, so it never runs past a lease another replica
/// may already have taken.
async fn run_once(log: &SharedLog, source: &Source, holder: &str, mut expires: Instant) {
    let name = &source.name;
    let renew = async {
        loop {
            // Renew a third of the way into the lease, counted from when
            // it was asked for, however long the answer took to arrive.
            sleep_until(expires - LEASE * 2 / 3).await;
            let asked = Instant::now();
            if !hold(log, name, holder, expires).await {
                tracing::warn!(source = %name, "lost the lease on an event source; stopping it");
                return;
            }
            expires = asked + LEASE;
        }
    };
    let run = async {
        let position = match log.source_position(name).await {
            Ok(position) => position,
            Err(error) => {
                tracing::error!(source = %name, %error, "could not read an event source's position");
                return;
            }
        };
        let feed = EventFeed {
            name: name.clone(),
            position,
            log: Arc::clone(log),
        };
        match (source.run)(feed).await {
            Ok(()) => tracing::info!(source = %name, "an event source returned; restarting it"),
            Err(error) => {
                tracing::error!(source = %name, %error, "an event source failed; restarting it");
            }
        }
    };
    tokio::select! {
        () = renew => {}
        () = run => {}
    }
}

#[cfg(test)]
mod tests;
