//! The document cache and the HTTP caching rules it follows: Python
//! `FastMCP`'s `_CIMDCacheEntry`, `_CIMDCachePolicy`, `_parse_cache_policy`,
//! and the bounded dictionary `CIMDFetcher` keeps.

use std::{
    cmp::Reverse,
    collections::HashMap,
    sync::Arc,
    time::{Duration, UNIX_EPOCH},
};

use http::{HeaderMap, HeaderName, HeaderValue, header};

use super::{
    CimdDocument, fetcher::FetchError, limits::registrable_domain, python::is_python_space,
};

/// The longest a document stays fresh, in seconds, whatever its response
/// says: an hour, the lifetime of a response that says nothing.  Python
/// has no limit; with one, a document that claims to stay fresh for days
/// is fetched again within the hour, so a change to it, or to the cache's
/// contents, takes effect soon.
const MAX_LIFETIME: f64 = 3600.0;

/// A cached document and what its response said about caching it.
#[derive(Clone, Debug)]
pub(super) struct Entry {
    pub(super) doc: Arc<CimdDocument>,
    pub(super) etag: Option<HeaderValue>,
    pub(super) last_modified: Option<HeaderValue>,
    /// When the document goes stale, in seconds since the Unix epoch.
    pub(super) expires_at: f64,
    /// How long the response said the document stays fresh, which a `304`
    /// without caching headers carries over.
    pub(super) freshness_lifetime: f64,
    /// Whether every use must revalidate the document (`no-cache`).
    pub(super) must_revalidate: bool,
    /// When a stale document's last refresh failed, the time before which
    /// it is served stale without another fetch.
    pub(super) retry_at: f64,
}

impl Entry {
    /// Whether the document may be used without asking its server.
    pub(super) fn is_fresh(&self, now: f64) -> bool {
        !self.must_revalidate && now < self.expires_at
    }

    /// Whether the document may still be served after its refresh is
    /// refused or fails: up to `max_staleness` seconds after it went
    /// stale, unless its response said every use must revalidate it.
    pub(super) fn is_usable_stale(&self, now: f64, max_staleness: f64) -> bool {
        !self.must_revalidate && now < self.expires_at + max_staleness
    }
}

/// The caching rules a response's headers set.
#[derive(Clone, Debug, PartialEq)]
pub(super) struct CachePolicy {
    pub(super) etag: Option<HeaderValue>,
    pub(super) last_modified: Option<HeaderValue>,
    pub(super) expires_at: f64,
    pub(super) freshness_lifetime: f64,
    pub(super) no_store: bool,
    pub(super) must_revalidate: bool,
}

impl CachePolicy {
    /// Reads the caching headers of a response received at `now`, as
    /// Python's `_parse_cache_policy` does: `max-age` wins over `Expires`,
    /// a response with neither lasts `default_ttl`, `no-store` keeps it out
    /// of the cache, and `no-cache` makes each use revalidate it.  Only the
    /// first `max-age` counts, even when it does not parse; Python takes
    /// whichever its set of directives yields first.
    pub(super) fn from_headers(headers: &HeaderMap, now: f64, default_ttl: Duration) -> Self {
        let cache_control = text(headers, &header::CACHE_CONTROL).unwrap_or_default();
        let directives: Vec<String> = cache_control
            .split(',')
            .map(|part| part.trim_matches(is_python_space).to_lowercase())
            .filter(|part| !part.is_empty())
            .collect();
        let max_age = directives
            .iter()
            .find_map(|directive| directive.strip_prefix("max-age="))
            .and_then(|value| python_int(value.trim_matches(is_python_space)));
        let expires = || {
            text(headers, &header::EXPIRES).and_then(|date| httpdate::parse_http_date(&date).ok())
        };
        let expires_at = match max_age {
            Some(seconds) => now + f64::from(seconds),
            None => expires().map_or(now + default_ttl.as_secs_f64(), |date| {
                date.duration_since(UNIX_EPOCH)
                    .map_or(0.0, |d| d.as_secs_f64())
            }),
        };
        let expires_at = expires_at.min(now + MAX_LIFETIME);
        Self {
            etag: joined(headers, &header::ETAG),
            last_modified: joined(headers, &header::LAST_MODIFIED),
            expires_at,
            freshness_lifetime: (expires_at - now).max(0.0),
            no_store: directives.iter().any(|d| d == "no-store"),
            must_revalidate: directives.iter().any(|d| d == "no-cache"),
        }
    }

    /// The rules for a `304` without `Cache-Control` or `Expires`, which
    /// may leave out headers that did not change: the cached lifetime and
    /// revalidation carry over from `now`.
    pub(super) fn carried_over(cached: &Entry, now: f64) -> Self {
        Self {
            etag: None,
            last_modified: None,
            expires_at: now + cached.freshness_lifetime,
            freshness_lifetime: cached.freshness_lifetime,
            no_store: false,
            must_revalidate: cached.must_revalidate,
        }
    }

    /// The cache entry for `doc` under these rules, keeping the validators
    /// of `previous` that the response did not replace, or `None` when the
    /// response said `no-store`.
    pub(super) fn entry(self, doc: Arc<CimdDocument>, previous: Option<&Entry>) -> Option<Entry> {
        (!self.no_store).then(|| Entry {
            doc,
            etag: self.etag.or_else(|| previous.and_then(|p| p.etag.clone())),
            last_modified: self
                .last_modified
                .or_else(|| previous.and_then(|p| p.last_modified.clone())),
            expires_at: self.expires_at,
            freshness_lifetime: self.freshness_lifetime,
            must_revalidate: self.must_revalidate,
            retry_at: 0.0,
        })
    }
}

/// Whether a response sets its own lifetime.
pub(super) fn has_freshness_headers(headers: &HeaderMap) -> bool {
    headers.contains_key(header::CACHE_CONTROL) || headers.contains_key(header::EXPIRES)
}

/// Every value of `name`, joined with `, ` as httpx joins a repeated
/// header, or `None` when there is none or it is empty, which Python treats
/// as absent.
fn joined(headers: &HeaderMap, name: &HeaderName) -> Option<HeaderValue> {
    let values: Vec<&[u8]> = headers
        .get_all(name)
        .iter()
        .map(HeaderValue::as_bytes)
        .collect();
    HeaderValue::from_bytes(&values.join(b", ".as_slice()))
        .ok()
        .filter(|value| !value.is_empty())
}

fn text(headers: &HeaderMap, name: &HeaderName) -> Option<String> {
    let value = joined(headers, name)?;
    Some(String::from_utf8_lossy(value.as_bytes()).into_owned())
}

/// Python's `int()` of a `max-age` value, floored at zero by `max(0, ..)`
/// and saturating at `u32::MAX`: an optional sign, then ASCII digits with
/// single underscores between them.
fn python_int(value: &str) -> Option<u32> {
    let (negative, digits) = match value.strip_prefix('-') {
        Some(digits) => (true, digits),
        None => (false, value.strip_prefix('+').unwrap_or(value)),
    };
    let well_formed = !digits.is_empty()
        && !digits.starts_with('_')
        && !digits.ends_with('_')
        && !digits.contains("__")
        && digits.chars().all(|c| c.is_ascii_digit() || c == '_');
    let magnitude = digits
        .bytes()
        .filter(u8::is_ascii_digit)
        .fold(0_u32, |total, digit| {
            total
                .saturating_mul(10)
                .saturating_add(u32::from(digit - b'0'))
        });
    well_formed.then_some(if negative { 0 } else { magnitude })
}

/// What the cache holds for a URL: its document, or the failure of its
/// last fetch until a retry is due.
#[derive(Clone, Debug)]
pub(super) enum Slot {
    Document(Entry),
    Failed { until: f64, error: FetchError },
}

impl Slot {
    /// Whether the slot still answers requests: a document that is fresh
    /// or may be served stale, or a failure not yet due for a retry.
    fn is_live(&self, now: f64, max_staleness: f64) -> bool {
        match self {
            Self::Document(entry) => entry.is_usable_stale(now, max_staleness),
            Self::Failed { until, .. } => now < *until,
        }
    }
}

/// The documents and failures of recent fetches, at most `capacity` of
/// them, and at most a sixteenth of that (at least 1) for one registrable
/// domain.  A new slot always gets in.  When its domain has its share, it
/// takes the place of one of that domain's slots; otherwise, when the
/// cache is full, the slots that are no longer live go first, and then one
/// of the slots of the domain that holds the most, one with a stale slot
/// first among those that hold as many.  Within a domain a stale
/// document or a failure goes before a fresh document, and the least
/// recently used first.  So a flood of documents from a few domains
/// replaces only their own slots and those of the next fullest domains,
/// and documents that claim to stay fresh cannot keep new clients out.
/// Python drops the oldest slot.
#[derive(Debug)]
pub(super) struct Cache {
    capacity: usize,
    max_staleness: f64,
    slots: HashMap<String, Held>,
    /// A counter that orders the uses of slots, so the least recently used
    /// one is the one with the lowest `used`.
    uses: u64,
}

/// A slot, the registrable domain of its URL, and the use counter at its
/// last store or lookup.
#[derive(Debug)]
struct Held {
    slot: Slot,
    domain: String,
    used: u64,
}

impl Cache {
    pub(super) fn new(capacity: usize, max_staleness: f64) -> Self {
        Self {
            capacity,
            max_staleness,
            slots: HashMap::new(),
            uses: 0,
        }
    }

    /// The slot for `url`, which now counts as its most recent use.
    pub(super) fn get(&mut self, url: &str) -> Option<&Slot> {
        self.uses += 1;
        let held = self.slots.get_mut(url)?;
        held.used = self.uses;
        Some(&held.slot)
    }

    pub(super) fn store(&mut self, url: &str, slot: Slot, now: f64) {
        if self.capacity == 0 {
            return;
        }
        let domain = registrable_domain(url);
        if !self.slots.contains_key(url) {
            let share = (self.capacity / 16).max(1);
            let in_domain = self.slots.values().filter(|h| h.domain == domain).count();
            if in_domain >= share {
                self.evict_from(&domain, now);
            } else if self.slots.len() >= self.capacity {
                let max_staleness = self.max_staleness;
                self.slots
                    .retain(|_, held| held.slot.is_live(now, max_staleness));
                if self.slots.len() >= self.capacity {
                    let fullest = self.fullest_domain(now);
                    self.evict_from(&fullest, now);
                }
            }
        }
        self.uses += 1;
        let used = self.uses;
        self.slots
            .insert(url.to_owned(), Held { slot, domain, used });
    }

    pub(super) fn remove(&mut self, url: &str) {
        self.slots.remove(url);
    }

    /// Drops one slot of `domain`: a stale document or a failure before a
    /// fresh document, the least recently used first.
    fn evict_from(&mut self, domain: &str, now: f64) {
        let victim = self
            .slots
            .iter()
            .filter(|(_, held)| held.domain == domain)
            .min_by_key(|(_, held)| (is_fresh(held, now), held.used))
            .map(|(url, _)| url.clone());
        self.slots.retain(|url, _| Some(url) != victim.as_ref());
    }

    /// The domain that holds the most slots; among those, one with a stale
    /// document or a failure, and then the one whose least recently used
    /// slot is the oldest.
    fn fullest_domain(&self, now: f64) -> String {
        let mut domains: HashMap<&str, (usize, bool, Reverse<u64>)> = HashMap::new();
        for held in self.slots.values() {
            let (count, stale, oldest) =
                domains
                    .entry(&held.domain)
                    .or_insert((0, false, Reverse(u64::MAX)));
            *count += 1;
            *stale |= !is_fresh(held, now);
            *oldest = (*oldest).max(Reverse(held.used));
        }
        let fullest = domains.into_iter().max_by_key(|(_, rank)| *rank);
        fullest.map_or_else(String::new, |(domain, _)| domain.to_owned())
    }
}

/// Whether `held` is a document that is still fresh at `now`.
fn is_fresh(held: &Held, now: f64) -> bool {
    matches!(&held.slot, Slot::Document(entry) if entry.is_fresh(now))
}

#[cfg(test)]
mod tests {
    use std::{sync::Arc, time::Duration};

    use http::{HeaderMap, HeaderName, HeaderValue};
    use rstest::rstest;
    use serde_json::{Value, json};

    use super::{Cache, CachePolicy, Entry, Slot};
    use crate::cimd::{CimdDocument, fetcher::FetchError};

    const HOUR: Duration = Duration::from_secs(3600);

    fn headers(pairs: &[(&str, &str)]) -> HeaderMap {
        pairs
            .iter()
            .map(|(name, value)| {
                (
                    HeaderName::try_from(*name).unwrap(),
                    HeaderValue::from_str(value).unwrap(),
                )
            })
            .collect::<Vec<_>>()
            .into_iter()
            .fold(HeaderMap::new(), |mut map, (name, value)| {
                map.append(name, value);
                map
            })
    }

    fn text(value: Option<&HeaderValue>) -> Value {
        value.map_or(Value::Null, |v| json!(v.to_str().unwrap()))
    }

    /// What Python's policy for the record's headers would say, written as
    /// the vector file writes it.
    fn replay(record: &Value) -> Value {
        let pairs: Vec<(&str, &str)> = record["headers"]
            .as_object()
            .unwrap()
            .iter()
            .map(|(name, value)| (name.as_str(), value.as_str().unwrap()))
            .collect();
        let policy =
            CachePolicy::from_headers(&headers(&pairs), record["now"].as_f64().unwrap(), HOUR);
        json!({
            "headers": record["headers"],
            "now": record["now"],
            "expires_at": policy.expires_at,
            "freshness_lifetime": policy.freshness_lifetime,
            "no_store": policy.no_store,
            "must_revalidate": policy.must_revalidate,
            "etag": text(policy.etag.as_ref()),
            "last_modified": text(policy.last_modified.as_ref()),
        })
    }

    #[test]
    fn every_cache_vector_matches_python() {
        let golden: Value =
            serde_json::from_str(include_str!("../../tests/golden/cimd.json")).unwrap();
        let records = golden["cache"].as_array().unwrap();
        let mismatches: Vec<(Value, &Value)> = records
            .iter()
            .map(|r| (replay(r), r))
            .filter(|(got, want)| got != *want)
            .collect();
        assert_eq!((records.len(), mismatches), (14, vec![]));
    }

    #[rstest]
    #[case::huge_max_age(&[("cache-control", "max-age=99999999999999999999999")], 3600.0)]
    #[case::a_day(&[("cache-control", "max-age=86400")], 3600.0)]
    #[case::underscores(&[("cache-control", "max-age=1_0")], 10.0)]
    #[case::plus_sign(&[("cache-control", "max-age=+7")], 7.0)]
    #[case::double_underscore(&[("cache-control", "max-age=1__0")], 3600.0)]
    #[case::trailing_underscore(&[("cache-control", "max-age=1_")], 3600.0)]
    #[case::leading_underscore(&[("cache-control", "max-age=_1")], 3600.0)]
    #[case::empty_max_age(&[("cache-control", "max-age=")], 3600.0)]
    #[case::first_max_age_wins(&[("cache-control", "max-age=bad"), ("cache-control", "max-age=5")], 3600.0)]
    #[case::repeated_headers_join(&[("cache-control", "public"), ("cache-control", "max-age=5")], 5.0)]
    #[case::far_future_expires(&[("expires", "Fri, 31 Dec 9999 23:59:59 GMT")], 3600.0)]
    fn lifetimes_from_odd_headers_stay_finite(
        #[case] pairs: &[(&str, &str)],
        #[case] lifetime: f64,
    ) {
        let policy = CachePolicy::from_headers(&headers(pairs), 1_700_000_000.0, HOUR);
        assert_eq!(policy.freshness_lifetime, lifetime);
    }

    #[test]
    fn repeated_validators_join_and_empty_ones_are_absent() {
        let policy = CachePolicy::from_headers(
            &headers(&[("etag", "\"a\""), ("etag", "\"b\""), ("last-modified", "")]),
            0.0,
            HOUR,
        );
        assert_eq!(
            (text(policy.etag.as_ref()), policy.last_modified),
            (json!("\"a\", \"b\""), None)
        );
    }

    fn document(url: &str) -> Arc<CimdDocument> {
        Arc::new(
            CimdDocument::from_json(
                json!({"client_id": url, "redirect_uris": ["http://localhost/cb"]})
                    .to_string()
                    .as_bytes(),
            )
            .unwrap(),
        )
    }

    fn entry(url: &str) -> Entry {
        let policy = CachePolicy::from_headers(&HeaderMap::new(), 0.0, HOUR);
        policy.entry(document(url), None).unwrap()
    }

    #[test]
    fn a_new_policy_keeps_the_validators_the_response_left_out() {
        let first = CachePolicy::from_headers(
            &headers(&[("etag", "\"v1\""), ("last-modified", "yesterday")]),
            0.0,
            HOUR,
        );
        let previous = first.entry(document("https://a.example/m"), None).unwrap();
        let second = CachePolicy::from_headers(&headers(&[("etag", "\"v2\"")]), 0.0, HOUR);
        let next = second.entry(previous.doc.clone(), Some(&previous)).unwrap();
        assert_eq!(
            (text(next.etag.as_ref()), text(next.last_modified.as_ref())),
            (json!("\"v2\""), json!("yesterday"))
        );
    }

    #[test]
    fn a_carried_over_policy_restarts_the_cached_lifetime() {
        let cached = Entry {
            freshness_lifetime: 60.0,
            must_revalidate: true,
            ..entry("https://a.example/m")
        };
        let policy = CachePolicy::carried_over(&cached, 1000.0);
        assert_eq!(
            (
                policy.expires_at,
                policy.freshness_lifetime,
                policy.must_revalidate,
                policy.no_store
            ),
            (1060.0, 60.0, true, false)
        );
    }

    fn failed(until: f64) -> Slot {
        Slot::Failed {
            until,
            error: FetchError::new("down"),
        }
    }

    /// A document fetched at 0 that stays fresh for an hour.
    fn hour_long() -> Slot {
        fetched_at(0.0)
    }

    /// A document fetched at `now` that stays fresh for an hour.
    fn fetched_at(now: f64) -> Slot {
        let policy = CachePolicy::from_headers(&HeaderMap::new(), now, HOUR);
        Slot::Document(policy.entry(document("https://a.example/m"), None).unwrap())
    }

    /// The URL of a document named `name`, on a registrable domain of its
    /// own unless the name has a dot: `a` is at `a.example`, `a.x` at
    /// `x.example`.
    fn at(name: &str) -> String {
        format!("https://{name}.example/m")
    }

    /// Which of the documents `names` the cache holds.
    fn held(cache: &mut Cache, names: &[&'static str]) -> Vec<&'static str> {
        names
            .iter()
            .copied()
            .filter(|name| cache.get(&at(name)).is_some())
            .collect()
    }

    #[test]
    fn a_full_cache_drops_slots_that_are_no_longer_live_first() {
        let mut cache = Cache::new(2, 0.0);
        cache.store(&at("fresh"), hour_long(), 0.0);
        cache.store(&at("failed"), failed(30.0), 10.0);
        cache.store(&at("new"), hour_long(), 40.0);
        assert_eq!(
            held(&mut cache, &["fresh", "failed", "new"]),
            ["fresh", "new"]
        );
    }

    #[test]
    fn a_full_cache_evicts_a_stale_document_before_a_fresher_one() {
        let mut cache = Cache::new(2, 86_400.0);
        cache.store(&at("stale"), hour_long(), 0.0);
        cache.store(&at("fresh"), fetched_at(3000.0), 3000.0);
        cache.get(&at("stale"));
        cache.store(&at("new"), hour_long(), 3700.0);
        assert_eq!(
            held(&mut cache, &["stale", "fresh", "new"]),
            ["fresh", "new"]
        );
    }

    #[test]
    fn a_full_cache_evicts_the_least_recently_used_fresh_document() {
        let mut cache = Cache::new(2, 0.0);
        cache.store(&at("a"), hour_long(), 0.0);
        cache.store(&at("b"), hour_long(), 0.0);
        cache.get(&at("a"));
        cache.store(&at("c"), hour_long(), 0.0);
        assert_eq!(held(&mut cache, &["a", "b", "c"]), ["a", "c"]);
    }

    #[test]
    fn replacing_a_url_in_a_full_cache_evicts_nothing() {
        let mut cache = Cache::new(2, 0.0);
        cache.store(&at("a"), hour_long(), 0.0);
        cache.store(&at("b"), hour_long(), 0.0);
        cache.store(&at("a"), failed(30.0), 0.0);
        assert_eq!(held(&mut cache, &["a", "b"]), ["a", "b"]);
    }

    /// A cache of 32 documents, so 2 per registrable domain, that stored
    /// `names` in order.
    fn storing(names: &[String]) -> Cache {
        let mut cache = Cache::new(32, 0.0);
        for name in names {
            cache.store(&at(name), hour_long(), 0.0);
        }
        cache
    }

    fn names(list: &[&str]) -> Vec<String> {
        list.iter().map(|name| (*name).to_owned()).collect()
    }

    #[test]
    fn a_domain_at_its_share_replaces_its_own_least_recently_used_document() {
        let mut cache = storing(&names(&["victim", "a.flood", "b.flood", "c.flood"]));
        assert_eq!(
            held(&mut cache, &["victim", "a.flood", "b.flood", "c.flood"]),
            ["victim", "b.flood", "c.flood"]
        );
    }

    /// Two domains with one document each, stored first, then 15 domains
    /// with two each, which fills the cache, then one more.
    fn full_then_one_more() -> Vec<String> {
        let pairs = (0..15).flat_map(|n| [format!("a.p{n}"), format!("b.p{n}")]);
        names(&["s1", "s2"])
            .into_iter()
            .chain(pairs)
            .chain(names(&["new"]))
            .collect()
    }

    #[test]
    fn a_full_cache_evicts_from_the_domain_holding_the_most_documents() {
        let mut cache = storing(&full_then_one_more());
        assert_eq!(
            held(&mut cache, &["s1", "s2", "a.p0", "b.p0", "new"]),
            ["s1", "s2", "b.p0", "new"]
        );
    }

    #[test]
    fn a_removed_document_frees_its_place() {
        let mut cache = Cache::new(1, 0.0);
        cache.store(&at("a"), hour_long(), 0.0);
        cache.remove(&at("a"));
        cache.store(&at("b"), hour_long(), 0.0);
        assert!(cache.get(&at("b")).is_some());
    }

    #[test]
    fn a_cache_of_size_zero_keeps_nothing() {
        let mut cache = Cache::new(0, 0.0);
        cache.store(&at("a"), hour_long(), 0.0);
        assert!(cache.get(&at("a")).is_none());
    }
}
