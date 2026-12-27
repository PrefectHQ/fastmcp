//! What webhook delivery keeps in the store, under the collection and keys
//! Python uses: `sub-<id>`, `progress-<id>`, `index-<event>`,
//! `client-<digest>`, `verified-<digest>`, `verifying-<digest>`, and
//! `sending-<id>`.

mod renewal;

use std::{
    collections::HashMap,
    time::{Duration, SystemTime},
};

use fastmcp::{
    AccessToken,
    protocol::JsonObject,
    store::{Store as _, Ttl},
};
use serde::{Deserialize, Serialize, de::DeserializeOwned};
use serde_json::Value;

use super::{
    Webhooks,
    canonical::{digest, python_iso, timestamp},
};
use crate::{BoxError, types::to_object, wire::parse_time};

/// The store collection webhook delivery keeps its records in.
pub(super) const COLLECTION: &str = "fastmcp-events-webhooks";

/// How many times a subscription is added to an index that racing writers
/// keep dropping it from.
const INDEX_ATTEMPTS: usize = 5;
/// The most a re-check of an index waits on top of twice the write's time,
/// to spread racing writers apart.
const INDEX_JITTER: Duration = Duration::from_millis(10);

/// Times as Python's `_iso` writes them, read back with any RFC 3339 offset.
mod iso {
    use std::time::SystemTime;

    use serde::{Deserialize as _, Deserializer, Serializer, de::Error as _};

    pub(super) fn serialize<S: Serializer>(at: &SystemTime, s: S) -> Result<S::Ok, S::Error> {
        s.serialize_str(&super::python_iso(*at))
    }

    pub(super) fn deserialize<'de, D: Deserializer<'de>>(d: D) -> Result<SystemTime, D::Error> {
        let text = String::deserialize(d)?;
        super::parse_time(&text).ok_or_else(|| D::Error::custom("not an RFC 3339 time"))
    }

    pub(super) mod option {
        use std::time::SystemTime;

        use serde::{Deserialize as _, Deserializer, Serializer, de::Error as _};

        #[expect(
            clippy::ref_option,
            reason = "serde's `with` passes the field by reference"
        )]
        pub(in super::super) fn serialize<S: Serializer>(
            at: &Option<SystemTime>,
            s: S,
        ) -> Result<S::Ok, S::Error> {
            match at {
                Some(at) => s.serialize_str(&super::super::python_iso(*at)),
                None => s.serialize_none(),
            }
        }

        pub(in super::super) fn deserialize<'de, D: Deserializer<'de>>(
            d: D,
        ) -> Result<Option<SystemTime>, D::Error> {
            let text = Option::<String>::deserialize(d)?;
            text.map(|text| {
                super::super::parse_time(&text)
                    .ok_or_else(|| D::Error::custom("not an RFC 3339 time"))
            })
            .transpose()
        }
    }
}

/// What the client asked for, written only by `events/subscribe`: Python's
/// `_Subscription`.
#[derive(Clone, Debug, Deserialize, PartialEq, Serialize)]
pub(super) struct Subscription {
    pub(super) id: String,
    pub(super) principal: String,
    /// The subscriber's access token as of its latest subscribe, without
    /// the bearer token: readers and filters see it during delivery.
    pub(super) identity: JsonObject,
    pub(super) url: String,
    pub(super) name: String,
    pub(super) arguments: JsonObject,
    pub(super) secret: String,
    #[serde(with = "iso")]
    pub(super) refresh_before: SystemTime,
}

impl Subscription {
    /// The identity as an access token with an empty token string.
    pub(super) fn token(&self) -> serde_json::Result<AccessToken> {
        let mut identity = self.identity.clone();
        identity.insert("token".to_owned(), Value::String(String::new()));
        serde_json::from_value(Value::Object(identity))
    }
}

/// A verifier may have copied the bearer token into a claim. Scrub
/// those copies while we still have the original token to compare.
pub(super) fn identity_of(token: &AccessToken) -> JsonObject {
    let mut identity = to_object(token).unwrap_or_default();
    identity.remove("token");
    identity.insert("claims".to_owned(), token.redacted_claims());
    identity
}

/// How far delivery got, written by the sender: Python's `_Progress`.
#[derive(Clone, Debug, Default, Deserialize, Serialize)]
pub(super) struct Progress {
    #[serde(default)]
    pub(super) cursor: Option<String>,
    #[serde(default)]
    pub(super) max_age_ms: Option<u64>,
    #[serde(default, with = "iso::option")]
    pub(super) last_delivery_at: Option<SystemTime>,
    #[serde(default)]
    pub(super) last_error: Option<String>,
    #[serde(default, with = "iso::option")]
    pub(super) failed_since: Option<SystemTime>,
    #[serde(default)]
    pub(super) attempts: u32,
    #[serde(default, with = "iso::option")]
    pub(super) next_attempt_at: Option<SystemTime>,
    /// The event that `failed_since` and `attempts` count, so replaying an
    /// earlier event of its batch does not restart its retry window.
    #[serde(default)]
    pub(super) failing: Option<String>,
    /// A gap was met since the last refresh, which reports it as
    /// `truncated`.
    #[serde(default)]
    pub(super) truncated: bool,
}

impl Progress {
    /// Replaying an earlier event of the same batch must leave the failing
    /// event's error and retry window intact.
    pub(super) fn delivered(&mut self, identity: &str, now: SystemTime) {
        self.last_delivery_at = Some(now);
        if self
            .failing
            .as_deref()
            .is_none_or(|failing| failing == identity)
        {
            self.last_error = None;
            self.clear_failure();
        }
    }

    pub(super) fn clear_failure(&mut self) {
        self.failing = None;
        self.failed_since = None;
        self.attempts = 0;
        self.next_attempt_at = None;
    }
}

#[derive(Deserialize, Serialize)]
struct Claim {
    by: String,
}

pub(super) fn subscription_key(id: &str) -> String {
    format!("sub-{id}")
}

fn progress_key(id: &str) -> String {
    format!("progress-{id}")
}

pub(super) fn event_index(name: &str) -> String {
    format!("index-{name}")
}

pub(super) fn client_index(principal: &str) -> String {
    format!(
        "client-{}",
        &digest(&[Value::String(principal.to_owned())])[..32]
    )
}

fn claim_key(id: &str) -> String {
    format!("sending-{id}")
}

impl Webhooks {
    pub(super) fn now(&self) -> SystemTime {
        self.config.clock.now()
    }

    pub(super) async fn get<T: DeserializeOwned>(&self, key: &str) -> Result<Option<T>, BoxError> {
        let Some(value) = self.config.store.get(COLLECTION, key).await? else {
            return Ok(None);
        };
        Ok(Some(serde_json::from_value(Value::Object(value))?))
    }

    pub(super) async fn put<T: Serialize>(
        &self,
        key: &str,
        value: &T,
        ttl: Duration,
    ) -> Result<(), BoxError> {
        let value = to_object(value)?;
        // A TTL is never zero here, but a store refuses one that is.
        let ttl = Ttl::After(ttl.max(Duration::from_millis(1)));
        Ok(self.config.store.put(COLLECTION, key, value, ttl).await?)
    }

    pub(super) async fn remove(&self, key: &str) -> Result<(), BoxError> {
        self.config.store.delete(COLLECTION, key).await?;
        Ok(())
    }

    pub(super) async fn load_subscription(
        &self,
        id: &str,
    ) -> Result<Option<Subscription>, BoxError> {
        self.get(&subscription_key(id)).await
    }

    pub(super) async fn load_progress(&self, id: &str) -> Result<Option<Progress>, BoxError> {
        self.get(&progress_key(id)).await
    }

    /// Keeps progress for the longest lease rather than this one: a
    /// refresh can extend the lease while a sender holding the old one is
    /// still saving.  Progress that outlives its subscription is never
    /// read.
    pub(super) async fn save_progress(
        &self,
        id: &str,
        progress: &Progress,
    ) -> Result<(), BoxError> {
        self.put(&progress_key(id), progress, self.config.max_ttl)
            .await
    }

    pub(super) async fn remove_progress(&self, id: &str) -> Result<(), BoxError> {
        self.remove(&progress_key(id)).await
    }

    /// Makes a refreshed subscription's progress last as long as its lease,
    /// and returns whether it recorded a gap, which it clears to report to
    /// the client once.  The sender owns the progress and may have moved it
    /// on since the refresh read it, so it is read again and written back
    /// as it is.  A record that is gone is not recreated: the subscription
    /// was removed meanwhile.
    pub(super) async fn keep_progress(&self, id: &str) -> Result<bool, BoxError> {
        let stored = self.load_progress(id).await?;
        let truncated = stored.as_ref().is_some_and(|progress| progress.truncated);
        if let Some(mut progress) = stored {
            progress.truncated = false;
            self.save_progress(id, &progress).await?;
        }
        Ok(truncated)
    }

    /// The live subscription IDs under `key`, with when each lapses.  The
    /// store cannot list keys, so each event type and each client keeps an
    /// index.
    pub(super) async fn index(&self, key: &str) -> Result<HashMap<String, f64>, BoxError> {
        let stored: HashMap<String, f64> = self.get(key).await?.unwrap_or_default();
        let now = timestamp(self.now());
        Ok(stored
            .into_iter()
            .filter(|(_, until)| *until > now)
            .collect())
    }

    async fn set_index(&self, key: &str, entries: &HashMap<String, f64>) -> Result<(), BoxError> {
        self.put(key, entries, self.config.max_ttl).await
    }

    /// Adds `id` to the index under `key` until `until`.  The store has no
    /// compare-and-swap, so a subscribe or unsubscribe racing this one can
    /// write the index back without the entry, and the subscription would
    /// go unsent until its next refresh.  So it checks again after waiting
    /// longer than the racing write takes, and adds the entry back if it is
    /// gone.
    pub(super) async fn add_to_index(
        &self,
        key: &str,
        id: &str,
        until: f64,
    ) -> Result<(), BoxError> {
        for _ in 0..INDEX_ATTEMPTS {
            let started = tokio::time::Instant::now();
            let mut entries = self.index(key).await?;
            entries.insert(id.to_owned(), until);
            self.set_index(key, &entries).await?;
            let jitter = INDEX_JITTER.mul_f64(rand::random::<f64>());
            tokio::time::sleep(started.elapsed() * 2 + jitter).await;
            // The old entry may still be present after a lost refresh.
            // A stored deadline must cover the lease we are about to grant.
            if self
                .index(key)
                .await?
                .get(id)
                .is_some_and(|expiry| *expiry >= until)
            {
                return Ok(());
            }
        }
        Err(format!("could not add webhook subscription {id} to index {key}").into())
    }

    pub(super) async fn remove_from_index(&self, key: &str, id: &str) -> Result<(), BoxError> {
        let mut entries = self.index(key).await?;
        if entries.remove(id).is_some() {
            self.set_index(key, &entries).await?;
        }
        Ok(())
    }

    /// Removes a subscription, its progress, and its index entries.  The
    /// client index is left alone without a principal: an expired
    /// subscription's entry lapses by itself.
    pub(super) async fn forget(
        &self,
        name: &str,
        id: &str,
        principal: Option<&str>,
    ) -> Result<(), BoxError> {
        self.remove(&subscription_key(id)).await?;
        self.remove_progress(id).await?;
        self.remove_from_index(&event_index(name), id).await?;
        if let Some(principal) = principal {
            self.remove_from_index(&client_index(principal), id).await?;
        }
        Ok(())
    }

    /// A claim outlasts a POST and its retry wait. If the sender stops
    /// renewing it, another replica can resume delivery after this long.
    pub(super) fn claim_ttl(&self) -> Duration {
        (self.config.timeout * 3 + self.config.interval).max(Duration::from_millis(1))
    }

    fn sender(&self) -> Claim {
        Claim {
            by: self.config.sender_id.clone(),
        }
    }

    /// Claim the vacant turn in one operation so two senders cannot
    /// both start reading from the same cursor.
    pub(super) async fn claim(&self, id: &str) -> Result<bool, BoxError> {
        let value = to_object(&self.sender())?;
        let ttl = Ttl::After(self.claim_ttl());
        Ok(self
            .config
            .store
            .put_if_absent(COLLECTION, &claim_key(id), value, ttl)
            .await?)
    }

    /// Never reclaim a missing turn during a read. Another sender may
    /// already have advanced the cursor and released its own turn.
    pub(super) async fn extend_claim(&self, id: &str) -> Result<bool, BoxError> {
        if !self.owns_claim(id).await? {
            return Ok(false);
        }
        self.put(&claim_key(id), &self.sender(), self.claim_ttl())
            .await?;
        self.owns_claim(id).await
    }

    async fn owns_claim(&self, id: &str) -> Result<bool, BoxError> {
        let claim: Option<Claim> = self.get(&claim_key(id)).await?;
        Ok(claim.is_some_and(|claim| claim.by == self.config.sender_id))
    }

    pub(super) async fn release(&self, id: &str) -> Result<(), BoxError> {
        if self.owns_claim(id).await? {
            self.remove(&claim_key(id)).await?;
        }
        Ok(())
    }
}

#[cfg(test)]
mod tests;
