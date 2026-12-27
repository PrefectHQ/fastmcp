//! `events/subscribe` and `events/unsubscribe`: creating, refreshing, and
//! removing webhook subscriptions, and the challenge a callback URL answers
//! before its first delivery.

use std::{sync::Arc, time::Duration};

use base64::{Engine as _, prelude::BASE64_URL_SAFE_NO_PAD};
use fastmcp::{
    Context, ProtocolError,
    extension::Method,
    protocol::{ErrorCode, JsonObject},
};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use url::{Host, Url};

use super::{
    Webhooks,
    canonical::{digest, hex, principal, python_iso, timestamp},
    records::{Progress, Subscription, client_index, event_index, identity_of, subscription_key},
    sign::{constant_time_eq, secret_bytes},
};
use crate::{
    BoxError, CALLBACK_ENDPOINT_ERROR, EventError, EventsExtension, NOT_FOUND, RESOURCE_EXHAUSTED,
    error::{MASKED_RESPONSE, TERMINAL_CODES, masked},
    registration::{PollRequest, Registration},
    wire::at_least,
};

/// The parameters of `events/subscribe`.
#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(super) struct SubscribeParams {
    name: String,
    #[serde(default)]
    arguments: Option<JsonObject>,
    delivery: Target,
    #[serde(default)]
    cursor: Option<String>,
    #[serde(default)]
    max_age_ms: Option<i64>,
    #[serde(default)]
    ttl_ms: Option<i64>,
}

/// Where and how a subscription delivers.
#[derive(Debug, Deserialize)]
struct Target {
    #[serde(default)]
    #[expect(dead_code, reason = "read only to refuse a mode other than webhook")]
    mode: Mode,
    url: String,
    secret: String,
}

#[derive(Debug, Default, Deserialize)]
enum Mode {
    #[default]
    #[serde(rename = "webhook")]
    Webhook,
}

/// The parameters of `events/unsubscribe`.
#[derive(Debug, Deserialize)]
pub(super) struct UnsubscribeParams {
    name: String,
    #[serde(default)]
    arguments: Option<JsonObject>,
    delivery: Address,
}

#[derive(Debug, Deserialize)]
struct Address {
    url: String,
}

/// A per-host count of verification challenges in the current minute.
#[derive(Deserialize, Serialize)]
struct Window {
    count: u64,
    until: f64,
}

pub(super) fn methods(webhooks: &Webhooks, events: &EventsExtension) -> Vec<Method> {
    vec![
        Method::new("events/subscribe", {
            let (webhooks, events) = (webhooks.clone(), events.clone());
            move |ctx, params: SubscribeParams| {
                let (webhooks, events) = (webhooks.clone(), events.clone());
                async move { webhooks.subscribe(&events, &ctx, params).await }
            }
        }),
        Method::new("events/unsubscribe", {
            let (webhooks, events) = (webhooks.clone(), events.clone());
            move |ctx, params: UnsubscribeParams| {
                let (webhooks, events) = (webhooks.clone(), events.clone());
                async move { webhooks.unsubscribe(&events, &ctx, params).await }
            }
        }),
    ]
}

/// The ID of what `principal` subscribed to: the same from every replica
/// and in either language, so a refresh finds it.
fn subscription_id(principal: &str, url: &str, name: &str, arguments: &JsonObject) -> String {
    let parts = [
        json!(principal),
        json!(url),
        json!(name),
        Value::Object(arguments.clone()),
    ];
    format!("sub_{}", &digest(&parts)[..24])
}

fn no_replay(name: &str) -> EventError {
    EventError::unsupported(format!(
        "'{name}' keeps no cursor, so it cannot be delivered by webhook; poll or push it instead"
    ))
}

fn anonymous() -> EventError {
    EventError::forbidden("Webhook delivery requires an authenticated client")
}

fn invalid(message: impl Into<String>) -> EventError {
    EventError::new(ErrorCode::INVALID_PARAMS.0, message)
}

fn terminal(error: &BoxError) -> bool {
    error
        .downcast_ref::<EventError>()
        .is_some_and(|error| TERMINAL_CODES.contains(&error.code()))
}

/// Checks the callback URL and the secret before anything is stored, and
/// returns the URL's host as the per-host verification count keys it: an
/// address without brackets, or a name in lowercase ASCII.
fn check_target(url: &str, secret: &str) -> Result<String, EventError> {
    let host = Url::parse(url)
        .ok()
        .filter(|url| url.scheme() == "https")
        .and_then(|url| url.host().map(|host| host_text(&host)))
        .ok_or_else(|| invalid("delivery.url must be an https URL"))?;
    secret_bytes(secret).map_err(|error| invalid(format!("delivery.secret: {error}")))?;
    Ok(host)
}

fn host_text(host: &Host<&str>) -> String {
    match host {
        Host::Domain(name) => (*name).to_owned(),
        Host::Ipv4(ip) => ip.to_string(),
        Host::Ipv6(ip) => ip.to_string(),
    }
}

impl Webhooks {
    async fn subscribe(
        &self,
        events: &EventsExtension,
        ctx: &Context,
        params: SubscribeParams,
    ) -> Result<Value, ProtocolError> {
        let name = params.name.clone();
        let subscribed = self.try_subscribe(events, ctx, params).await;
        subscribed.map_err(|error| masked(&name, &error, MASKED_RESPONSE).into())
    }

    async fn try_subscribe(
        &self,
        events: &EventsExtension,
        ctx: &Context,
        params: SubscribeParams,
    ) -> Result<Value, BoxError> {
        // Clamped as milliseconds, which any u64 count fits in a Duration.
        let max_age_ms = at_least("maxAgeMs", params.max_age_ms, 0)?;
        let ttl_ms = at_least("ttlMs", params.ttl_ms, 0)?;
        let (registration, arguments) = events.subscription(ctx, &params.name, params.arguments)?;
        let token = ctx.access_token().ok_or_else(anonymous)?;
        let principal = principal(&token);
        let host = check_target(&params.delivery.url, &params.delivery.secret)?;
        registration.arguments(&arguments)?;
        let request = Request {
            registration,
            id: subscription_id(&principal, &params.delivery.url, &params.name, &arguments),
            arguments,
            principal,
            identity: identity_of(&token),
            host,
            raw_url: params.delivery.url,
            secret: params.delivery.secret,
            cursor: params.cursor,
            max_age_ms,
            ttl_ms,
        };
        let existing = self.load_subscription(&request.id).await?;
        let client_key = client_index(&request.principal);
        let reserved = existing.is_none() && self.config.max_per_client > 0;
        let subscribed = async {
            if reserved {
                self.reserve(&client_key, &request.id).await?;
            }
            self.subscribe_reserved(ctx, &request, existing.as_ref())
                .await
        }
        .await;
        if reserved && subscribed.is_err() && self.load_subscription(&request.id).await?.is_none() {
            // A request dropped before this point leaves its reservation to
            // lapse with the index entry.
            self.remove_from_index(&client_key, &request.id).await?;
        }
        subscribed
    }

    /// Takes a place among the client's subscriptions before anything
    /// slow.  It is written first and counted after, so concurrent
    /// subscribes see each other: when they overflow the limit together,
    /// each may refuse, which errs on the side of the limit.
    async fn reserve(&self, key: &str, id: &str) -> Result<(), BoxError> {
        let max = self.config.max_per_client;
        let until = timestamp(self.now() + self.config.max_ttl);
        self.add_to_index(key, id, until).await?;
        if self.index(key).await?.len() > max {
            self.remove_from_index(key, id).await?;
            let error = EventError::new(
                RESOURCE_EXHAUSTED,
                "Too many webhook subscriptions for this client",
            )
            .with_data(json!({ "limit": "subscriptions", "max": max }));
            return Err(error.into());
        }
        Ok(())
    }

    async fn subscribe_reserved(
        &self,
        ctx: &Context,
        request: &Request,
        existing: Option<&Subscription>,
    ) -> Result<Value, BoxError> {
        let id = &request.id;
        let stored = match existing {
            Some(previous) => self
                .load_progress(id)
                .await?
                .map(|progress| (previous, progress)),
            None => None,
        };
        let created = stored.is_none();
        let (progress, mut truncated) = match stored {
            // New, or lost to a restart of a memory store: start where the
            // client says, which is how a lapsed subscription recovers.
            None => self.start_at(ctx, request).await?,
            Some((previous, progress)) => {
                self.recheck(ctx, request, previous, &progress).await?;
                (progress, false)
            }
        };
        self.verify_endpoint(request).await?;
        let grant = self.grant(request.ttl_ms);
        let subscription = Subscription {
            id: id.clone(),
            principal: request.principal.clone(),
            identity: request.identity.clone(),
            url: request.raw_url.clone(),
            name: request.registration.name().to_owned(),
            arguments: request.arguments.clone(),
            secret: request.secret.clone(),
            refresh_before: self.now() + grant,
        };
        self.publish(&subscription, grant, existing, created.then_some(&progress))
            .await?;
        if !created {
            truncated = self.keep_progress(id).await?;
        }
        let mut result = json!({
            "id": id,
            "refreshBefore": python_iso(subscription.refresh_before),
            "cursor": progress.cursor,
            "truncated": truncated,
            "resultType": "complete",
        });
        if existing.is_some() {
            result["deliveryStatus"] = without_nulls(json!({
                "active": true,
                "lastDeliveryAt": progress.last_delivery_at.map(python_iso),
                "lastError": progress.last_error,
                "failedSince": progress.failed_since.map(python_iso),
            }));
        }
        Ok(without_nulls(result))
    }

    /// Publish a new subscription only after saving its progress. On
    /// refresh, keep the previous lease if either index cannot be renewed.
    async fn publish(
        &self,
        sub: &Subscription,
        grant: Duration,
        existing: Option<&Subscription>,
        initial: Option<&Progress>,
    ) -> Result<(), BoxError> {
        let id = &sub.id;
        if let Some(progress) = initial {
            self.save_progress(id, progress).await?;
        }
        if let Some(previous) = existing {
            return self.renew(previous, sub, grant).await;
        }

        let key = subscription_key(id);
        let until = timestamp(sub.refresh_before);
        let event = event_index(&sub.name);
        let client = client_index(&sub.principal);
        // The sender removes orphaned index entries. Publish the event
        // index last so it never discovers an incomplete subscription.
        let result = async {
            self.put(&key, sub, grant).await?;
            self.add_to_index(&client, id, until).await?;
            self.add_to_index(&event, id, until).await
        }
        .await;
        if result.is_err() {
            // Compare the stored representation, which rounds timestamps
            // to microseconds, to avoid deleting a concurrent refresh.
            match self.get::<Value>(&key).await? {
                Some(current) if current == json!(sub) => {
                    self.forget(&sub.name, id, Some(&sub.principal)).await?;
                }
                None => self.remove_progress(id).await?,
                Some(_) => {}
            }
        }
        result
    }

    /// The lease for a suggested `ttlMs`: the longest without one, and no
    /// lease without an end, which SEP-3415 allows.
    fn grant(&self, ttl_ms: Option<u64>) -> Duration {
        let (min, max) = (self.config.min_ttl, self.config.max_ttl);
        ttl_ms.map_or(max, |ttl| Duration::from_millis(ttl).clamp(min, max))
    }

    /// Where a new subscription starts delivering, and whether that skips
    /// events.  Nothing is sent, so a reader's batch is not capped here.
    async fn start_at(
        &self,
        ctx: &Context,
        request: &Request,
    ) -> Result<(Progress, bool), BoxError> {
        let registration = &request.registration;
        let poll = PollRequest {
            arguments: request.arguments.clone(),
            cursor: request.cursor.clone(),
            max_age: request
                .cursor
                .as_ref()
                .and(request.max_age_ms)
                .map(Duration::from_millis),
            max_events: request.cursor.as_ref().map(|_| 1),
            reader_cap: None,
        };
        let batch = registration.poll(ctx, poll).await?;
        // A client-supplied cursor cannot make a live-only reader replayable.
        let position = batch.cursor.ok_or_else(|| no_replay(registration.name()))?;
        if request.cursor.is_none() || (batch.truncated && batch.events.is_empty()) {
            let progress = Progress {
                cursor: Some(position),
                ..Progress::default()
            };
            return Ok((progress, batch.truncated));
        }
        // Events are waiting after the cursor: the sender replays them.
        let progress = Progress {
            cursor: request.cursor.clone(),
            max_age_ms: request.max_age_ms,
            ..Progress::default()
        };
        Ok((progress, batch.truncated))
    }

    /// Reads once as the caller, so a refresh after access is revoked
    /// fails.  Nothing is sent and the progress is left as it is.  A
    /// refusal ends the subscription, as it would on the sender's next
    /// read.
    async fn recheck(
        &self,
        ctx: &Context,
        request: &Request,
        previous: &Subscription,
        progress: &Progress,
    ) -> Result<(), BoxError> {
        let poll = PollRequest {
            arguments: request.arguments.clone(),
            cursor: progress.cursor.clone(),
            max_age: progress.max_age_ms.map(Duration::from_millis),
            max_events: Some(1),
            reader_cap: None,
        };
        let error = match request.registration.poll(ctx, poll).await {
            Ok(batch) if batch.cursor.is_some() => return Ok(()),
            Ok(_) => BoxError::from(no_replay(request.registration.name())),
            Err(error) => error,
        };
        // A slower check must not revoke a different identity's renewal.
        if terminal(&error) && self.load_subscription(&request.id).await?.as_ref() == Some(previous)
        {
            let name = request.registration.name();
            self.forget(name, &request.id, Some(&request.principal))
                .await?;
        }
        Err(error)
    }

    /// Confirms the receiver wants deliveries before the first one.  The
    /// receiver echoes a one-time challenge, signed like a delivery, so no
    /// one can point a subscription at a URL that did not agree to it.  A
    /// confirmation covers one client's subscriptions to one URL for the
    /// longest lease, renewed by every subscribe.
    async fn verify_endpoint(&self, request: &Request) -> Result<(), BoxError> {
        let parts = [json!(request.principal), json!(request.raw_url)];
        let key = format!("verified-{}", &digest(&parts)[..32]);
        let verified = json!({ "verified": true });
        if self.get::<Value>(&key).await?.is_some() {
            return self.put(&key, &verified, self.config.max_ttl).await;
        }
        self.count_verification(&request.host).await?;
        let challenge = BASE64_URL_SAFE_NO_PAD.encode(rand::random::<[u8; 24]>());
        let message_id = format!("msg_verification_{}", hex(&rand::random::<[u8; 12]>()));
        let body = json!({ "type": "verification", "challenge": challenge });
        let answer = self
            .post(
                &request.raw_url,
                &request.secret,
                &message_id,
                &request.id,
                &body,
            )
            .await
            .map_err(|failure| {
                EventError::new(
                    CALLBACK_ENDPOINT_ERROR,
                    "The callback endpoint could not be verified",
                )
                .with_data(json!({ "reason": failure.category }))
            })?;
        let answer: Option<Value> = serde_json::from_slice(&answer).ok();
        let echoed = answer
            .as_ref()
            .and_then(|answer| answer.get("challenge")?.as_str());
        if !echoed.is_some_and(|echoed| constant_time_eq(echoed.as_bytes(), challenge.as_bytes())) {
            let error = EventError::new(
                CALLBACK_ENDPOINT_ERROR,
                "The callback endpoint did not echo the challenge",
            )
            .with_data(json!({ "reason": "challenge_failed" }));
            return Err(error.into());
        }
        self.put(&key, &verified, self.config.max_ttl).await
    }

    /// Refuses a challenge POST once `host` has had its share this minute.
    /// A fixed window counted in the store; concurrent subscribes can each
    /// miss the other's count, so the limit is approximate.
    async fn count_verification(&self, host: &str) -> Result<(), BoxError> {
        let max = self.config.max_per_host;
        if max == 0 {
            return Ok(());
        }
        let key = format!("verifying-{}", &digest(&[json!(host)])[..32]);
        let now = timestamp(self.now());
        let stored: Option<Window> = self.get(&key).await?;
        let mut window = stored
            .filter(|window| window.until > now)
            .unwrap_or(Window {
                count: 0,
                until: now + 60.0,
            });
        if window.count >= max as u64 {
            let error = EventError::new(
                RESOURCE_EXHAUSTED,
                "Too many verification requests to this host; try again later",
            )
            .with_data(json!({ "limit": "verifications", "max": max }));
            return Err(error.into());
        }
        window.count += 1;
        let ttl = Duration::from_secs_f64(window.until - now);
        self.put(&key, &window, ttl).await
    }

    async fn unsubscribe(
        &self,
        events: &EventsExtension,
        ctx: &Context,
        params: UnsubscribeParams,
    ) -> Result<Value, ProtocolError> {
        let name = params.name.clone();
        let removed = self.try_unsubscribe(events, ctx, params).await;
        removed.map_err(|error| masked(&name, &error, MASKED_RESPONSE).into())
    }

    /// Removes one subscription now, without waiting for its lease.
    async fn try_unsubscribe(
        &self,
        events: &EventsExtension,
        ctx: &Context,
        params: UnsubscribeParams,
    ) -> Result<Value, BoxError> {
        let (registration, arguments) = events.subscription(ctx, &params.name, params.arguments)?;
        let token = ctx.access_token().ok_or_else(anonymous)?;
        let principal = principal(&token);
        let id = subscription_id(
            &principal,
            &params.delivery.url,
            registration.name(),
            &arguments,
        );
        if self.load_subscription(&id).await?.is_none() {
            let error = EventError::new(NOT_FOUND, "No such subscription")
                .with_data(json!({ "kind": "subscription" }));
            return Err(error.into());
        }
        self.forget(registration.name(), &id, Some(&principal))
            .await?;
        Ok(json!({ "resultType": "complete" }))
    }
}

/// A checked `events/subscribe` request.
struct Request {
    registration: Arc<Registration>,
    id: String,
    arguments: JsonObject,
    principal: String,
    identity: JsonObject,
    /// The callback URL's host.
    host: String,
    /// The URL as the client sent it, which the ID and the store keep.
    raw_url: String,
    secret: String,
    cursor: Option<String>,
    max_age_ms: Option<u64>,
    ttl_ms: Option<u64>,
}

/// `value` without its null members, as Python's results leave out what is
/// unset.
fn without_nulls(mut value: Value) -> Value {
    if let Value::Object(map) = &mut value {
        map.retain(|_, member| !member.is_null());
    }
    value
}

#[cfg(test)]
mod tests;
