//! The sender: passes over every live subscription, each sending what one
//! subscription is owed, in order, one event per POST, with retries.
//!
//! A pass starts a delivery for each subscription that has none running
//! and does not wait for them, so a slow receiver holds up only its own
//! subscription.  At most [`MAX_IN_FLIGHT`] deliveries run at once, and at
//! most [`PER_PRINCIPAL`] of one client's, so one client's slow receivers
//! cannot take every place.

use std::{
    collections::{HashMap, HashSet},
    sync::{Arc, Mutex, MutexGuard, PoisonError},
    time::Duration,
};

use fastmcp::CancellationToken;
use serde_json::{Value, json};
use tokio::sync::Semaphore;
use tokio_util::task::TaskTracker;

use super::{
    Webhooks,
    canonical::{digest, python_iso},
    post::Failure,
    records::{Progress, Subscription},
};
use crate::{
    BoxError, EventError, EventsExtension,
    error::TERMINAL_CODES,
    registration::{PollRequest, RawEvent, Registration},
};

/// The most deliveries that run at once in one process.
const MAX_IN_FLIGHT: usize = 64;
/// The most deliveries of one client's subscriptions that run at once.  A
/// client at its share waits for a later pass.
const PER_PRINCIPAL: usize = 4;
/// The most events one delivery sends, so one busy subscription gives its
/// place back now and then.
const EVENTS_PER_PASS: usize = 100;
/// The longest wait between retries of one event.
const MAX_BACKOFF: Duration = Duration::from_secs(120);

/// The deliveries running in this process: by subscription, by client,
/// and in all.
#[derive(Debug)]
pub(super) struct Senders {
    running: Mutex<Running>,
    slots: Semaphore,
}

#[derive(Debug, Default)]
struct Running {
    subscriptions: HashSet<String>,
    principals: HashMap<String, usize>,
}

impl Default for Senders {
    fn default() -> Self {
        Self {
            running: Mutex::default(),
            slots: Semaphore::new(MAX_IN_FLIGHT),
        }
    }
}

impl Senders {
    fn running(&self) -> MutexGuard<'_, Running> {
        self.running.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Marks subscription `id` as having a delivery running, unless it
    /// already has one.
    fn start(self: &Arc<Self>, id: &str) -> Option<Busy> {
        let started = self.running().subscriptions.insert(id.to_owned());
        started.then(|| Busy {
            senders: Arc::clone(self),
            id: id.to_owned(),
        })
    }

    /// Counts one more delivery for `principal`, unless it has its share.
    fn admit(self: &Arc<Self>, principal: &str) -> Option<Admitted> {
        let mut running = self.running();
        let count = running.principals.entry(principal.to_owned()).or_default();
        if *count >= PER_PRINCIPAL {
            return None;
        }
        *count += 1;
        Some(Admitted {
            senders: Arc::clone(self),
            principal: principal.to_owned(),
        })
    }
}

/// A subscription's running delivery, ended when this drops.
struct Busy {
    senders: Arc<Senders>,
    id: String,
}

impl Drop for Busy {
    fn drop(&mut self) {
        self.senders.running().subscriptions.remove(&self.id);
    }
}

/// A delivery a client's share counts, given back when this drops.
struct Admitted {
    senders: Arc<Senders>,
    principal: String,
}

impl Drop for Admitted {
    fn drop(&mut self) {
        let mut running = self.senders.running();
        let count = running
            .principals
            .entry(self.principal.clone())
            .or_default();
        *count = count.saturating_sub(1);
        if *count == 0 {
            running.principals.remove(&self.principal);
        }
    }
}

/// The webhook-id of a control envelope: the same for every resend at one
/// position.
pub(super) fn control_id(kind: &str, subscription_id: &str, at: Option<&str>) -> String {
    let parts = [json!(subscription_id), json!(at.unwrap_or_default())];
    format!("msg_{kind}_{}", &digest(&parts)[..24])
}

/// Which event this is: its own ID, else a digest of where it was read
/// from and what it says.  Events appended after it do not change it, and
/// an event that replaces an evicted one at the same position does not
/// borrow its identity.
fn identity(previous: &str, event: &RawEvent) -> String {
    event.id.clone().unwrap_or_else(|| {
        let at = event.timestamp.map(python_iso);
        digest(&[
            json!(previous),
            json!(at),
            Value::Object(event.data.clone()),
        ])
    })
}

impl Webhooks {
    /// Sends until `cancel` is cancelled: a pass, then a wait for an emit
    /// in this process or the send interval.  Deliveries run on `tracker`,
    /// which the server's stop waits for.
    pub(super) async fn run(
        &self,
        events: &EventsExtension,
        cancel: &CancellationToken,
        tracker: &TaskTracker,
    ) {
        let emitted = Arc::clone(&events.shared().emitted);
        loop {
            // Registered before the pass, so an emit during it starts the
            // next one.
            let woken = emitted.notified();
            tokio::pin!(woken);
            woken.as_mut().enable();
            if let Err(error) = self.dispatch(events, cancel, tracker).await {
                tracing::error!(parent: None, %error, "a webhook delivery pass failed");
            }
            tokio::select! {
                () = woken => {}
                () = tokio::time::sleep(self.config.interval) => {}
                () = cancel.cancelled() => return,
            }
        }
    }

    /// Starts a delivery, on `tracker`, for every live subscription that
    /// has none running, and returns without waiting for them.
    pub(super) async fn dispatch(
        &self,
        events: &EventsExtension,
        cancel: &CancellationToken,
        tracker: &TaskTracker,
    ) -> Result<(), BoxError> {
        for registration in events.registrations() {
            let entries = self
                .index(&super::records::event_index(registration.name()))
                .await?;
            for id in entries.into_keys() {
                let Some(busy) = self.senders.start(&id) else {
                    continue;
                };
                let (webhooks, events) = (self.clone(), events.clone());
                let (registration, cancel) = (Arc::clone(&registration), cancel.clone());
                tracker.spawn(async move {
                    let _busy = busy;
                    // Never closed, so the permit is always granted.
                    let _slot = webhooks.senders.slots.acquire().await;
                    // Stopping drops a delivery mid-POST: its progress is not
                    // saved, so the next sender resends the same webhook-id,
                    // and its claim lapses within seconds.
                    let delivered = tokio::select! {
                        delivered = webhooks.deliver_claimed(&events, &registration, &id, &cancel) => delivered,
                        () = cancel.cancelled() => Ok(()),
                    };
                    if let Err(error) = delivered {
                        tracing::error!(parent: None, subscription = id, %error, "delivering a webhook subscription failed");
                    }
                });
            }
        }
        Ok(())
    }

    async fn deliver_claimed(
        &self,
        events: &EventsExtension,
        registration: &Registration,
        id: &str,
        cancel: &CancellationToken,
    ) -> Result<(), BoxError> {
        if !self.claim(id).await? {
            return Ok(());
        }
        let delivered = self.deliver_one(events, registration, id, cancel).await;
        let released = self.release(id).await;
        delivered.and(released)
    }

    async fn deliver_one(
        &self,
        events: &EventsExtension,
        registration: &Registration,
        id: &str,
        cancel: &CancellationToken,
    ) -> Result<(), BoxError> {
        let Some(sub) = self.load_subscription(id).await? else {
            return self.forget(registration.name(), id, None).await;
        };
        let Some(_admitted) = self.senders.admit(&sub.principal) else {
            return Ok(());
        };
        let mut progress = self.load_progress(id).await?.unwrap_or_default();
        if progress.next_attempt_at.is_some_and(|at| self.now() < at) {
            return Ok(());
        }
        let mut remaining = EVENTS_PER_PASS;
        while remaining > 0 {
            if remaining < EVENTS_PER_PASS && !self.still_live(&sub).await? {
                return Ok(());
            }
            // Readers and filters run as the subscriber, never as whoever
            // made the request this delivery runs beside.
            let ctx = events
                .subscriber_context(Some(&sub.token()?), cancel.clone())
                .ok_or("the events extension has not started")?;
            let request = PollRequest {
                arguments: sub.arguments.clone(),
                cursor: progress.cursor.clone(),
                max_age: progress.max_age_ms.map(Duration::from_millis),
                max_events: Some(1),
                reader_cap: Some(remaining),
            };
            // A reader can take longer than a claim. Renew halfway through
            // each turn without restarting the read, and drop it promptly
            // if another sender or a renewed subscription takes over.
            let read = registration.poll(&ctx, request);
            tokio::pin!(read);
            let result = loop {
                tokio::select! {
                    result = &mut read => break result,
                    () = tokio::time::sleep(self.claim_ttl() / 2) => {
                        if !self.still_live(&sub).await? {
                            return Ok(());
                        }
                    }
                }
            };
            // The read may have outlasted this lease. A renewed subscriber
            // must be checked again, even when the old read was refused.
            if !self.still_live(&sub).await? {
                return Ok(());
            }
            let batch = match result {
                Ok(batch) => batch,
                Err(error) => return self.unreadable(&sub, &error).await,
            };
            let Some(start) = progress.cursor.clone() else {
                // No position yet, since its progress was lost: start from
                // now.
                progress.cursor = batch.cursor;
                return self.save_progress(id, &progress).await;
            };
            if batch.truncated {
                progress.truncated = true;
                // Sent and retried like an event, ahead of the events after
                // it.
                let at = if batch.events.is_empty() {
                    batch.cursor.clone()
                } else {
                    Some(start.clone())
                };
                let retry = self.send_gap(&sub, &mut progress, &start, at).await;
                if !self.still_live(&sub).await? {
                    return Ok(());
                }
                if retry {
                    return self.save_progress(id, &progress).await;
                }
            }
            let mut previous = start.clone();
            let count = batch.events.len();
            for (position, event) in batch.events.iter().enumerate() {
                let identity = identity(&previous, event);
                previous.clone_from(&identity);
                let cursor = if position + 1 == count {
                    batch.cursor.clone()
                } else {
                    Some(start.clone())
                };
                let retry = self
                    .send_event(&sub, &mut progress, event, &identity, cursor)
                    .await;
                if !self.still_live(&sub).await? {
                    return Ok(());
                }
                if retry {
                    return self.save_progress(id, &progress).await;
                }
            }
            // Filters can drop every event on a page. Count that read too,
            // or a reader that always reports more can hold a slot forever.
            remaining -= count.max(1);
            progress.cursor = batch.cursor;
            progress.clear_failure();
            if !batch.has_more {
                // The replay the subscriber asked to age-limit is drained.
                progress.max_age_ms = None;
            }
            self.save_progress(id, &progress).await?;
            if batch.events.is_empty() && !batch.has_more {
                return Ok(());
            }
        }
        Ok(())
    }

    /// POSTs a gap envelope, and returns whether the delivery stops to
    /// retry it later.
    async fn send_gap(
        &self,
        sub: &Subscription,
        progress: &mut Progress,
        start: &str,
        at: Option<String>,
    ) -> bool {
        let gap = json!({ "type": "gap", "cursor": at });
        let gap_id = format!("gap-{start}");
        let message_id = control_id("gap", &sub.id, Some(start));
        match self
            .post(&sub.url, &sub.secret, &message_id, &sub.id, &gap)
            .await
        {
            Ok(_) => {
                if progress.failing.as_ref() == Some(&gap_id) {
                    progress.last_error = None;
                    progress.clear_failure();
                }
                false
            }
            Err(failure) => self.failed(progress, &gap_id, failure),
        }
    }

    /// POSTs one event with the cursor to resume after it, and returns
    /// whether the delivery stops to retry it later.
    async fn send_event(
        &self,
        sub: &Subscription,
        progress: &mut Progress,
        event: &RawEvent,
        identity: &str,
        cursor: Option<String>,
    ) -> bool {
        let mut payload = json!({
            "eventId": event.id.as_deref().unwrap_or(identity),
            "name": sub.name,
            "timestamp": python_iso(event.timestamp.unwrap_or_else(|| self.now())),
            "data": event.data,
            "cursor": cursor,
        });
        if let Some(meta) = &event.meta {
            payload["_meta"] = json!(meta);
        }
        // The same message gets the same ID from every replica and every
        // retry, so receivers can drop repeats.  Scoped to the subscription,
        // since every subscription sees the same event.
        let message_id = format!("msg_{}", &digest(&[json!(sub.id), json!(identity)])[..32]);
        match self
            .post(&sub.url, &sub.secret, &message_id, &sub.id, &payload)
            .await
        {
            Ok(_) => {
                progress.last_delivery_at = Some(self.now());
                // An earlier event of a batch resent ahead of the failing
                // one leaves that one's error and retry window as they are.
                if progress
                    .failing
                    .as_deref()
                    .is_none_or(|failing| failing == identity)
                {
                    progress.last_error = None;
                    progress.clear_failure();
                }
                false
            }
            Err(failure) => self.failed(progress, identity, failure),
        }
    }

    /// Ends the subscription when its read was refused for good, and
    /// otherwise leaves it for the next pass.
    async fn unreadable(&self, sub: &Subscription, error: &BoxError) -> Result<(), BoxError> {
        let refused = error
            .downcast_ref::<EventError>()
            .filter(|error| TERMINAL_CODES.contains(&error.code()));
        let Some(refused) = refused else {
            tracing::warn!(parent: None, event = sub.name, %error, "reading an event type for a webhook failed");
            return Ok(());
        };
        let envelope = json!({ "type": "terminated", "error": refused.to_json() });
        let message_id = control_id("terminated", &sub.id, None);
        if let Err(failure) = self
            .post(&sub.url, &sub.secret, &message_id, &sub.id, &envelope)
            .await
        {
            tracing::warn!(parent: None, subscription = sub.id, category = failure.category, "sending a terminated envelope failed");
        }
        if self.still_live(sub).await? {
            self.forget(&sub.name, &sub.id, Some(&sub.principal))
                .await?;
        }
        Ok(())
    }

    /// Keep the sending turn, but discard work from a different lease.
    /// A refresh can change scopes and signing secrets without changing
    /// the subscription ID. The next pass reads as the new identity.
    async fn still_live(&self, expected: &Subscription) -> Result<bool, BoxError> {
        if !self.extend_claim(&expected.id).await? {
            return Ok(false);
        }
        let current = self.load_subscription(&expected.id).await?;
        Ok(current.as_ref() == Some(expected) && expected.refresh_before > self.now())
    }

    /// Records a failed POST of `identity`, and returns whether the
    /// delivery stops to retry it later.  An event refused for good, or
    /// failing for longer than the retry window, is given up instead, and
    /// the delivery goes on past it.
    fn failed(&self, progress: &mut Progress, identity: &str, failure: Failure) -> bool {
        if progress.failing.as_deref() != Some(identity) {
            progress.clear_failure();
            progress.failing = Some(identity.to_owned());
        }
        if self.keep_retrying(progress, failure) {
            return true;
        }
        progress.clear_failure();
        false
    }

    /// Records a failed attempt, and returns whether the event is retried
    /// rather than given up.
    fn keep_retrying(&self, progress: &mut Progress, failure: Failure) -> bool {
        let now = self.now();
        progress.last_error = Some(failure.category.to_owned());
        if !failure.retry {
            return false;
        }
        let since = *progress.failed_since.get_or_insert(now);
        if now.duration_since(since).unwrap_or_default() > self.config.retry_window {
            tracing::warn!(parent: None, category = failure.category, "giving up on a webhook delivery");
            return false;
        }
        progress.attempts = progress.attempts.saturating_add(1);
        let factor = 2_u32.saturating_pow(progress.attempts - 1);
        let backoff = self.config.interval.saturating_mul(factor).min(MAX_BACKOFF);
        progress.next_attempt_at = Some(now + backoff);
        true
    }
}

#[cfg(test)]
mod tests;
