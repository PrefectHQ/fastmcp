//! A stored value with its times, in py-key-value's document format.

use std::time::{Duration, SystemTime};

use serde_json::{Map, Value};

use super::{StoreError, time};

/// How long a stored value lives.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Ttl {
    /// The value is kept until it is deleted.  Python passes `ttl=None` for
    /// the same.
    Never,
    /// The value expires this long after it is stored.  The duration must
    /// not be zero.
    After(Duration),
}

impl From<Duration> for Ttl {
    fn from(duration: Duration) -> Self {
        Self::After(duration)
    }
}

/// A stored value with the time it was stored and the time it expires.  Its
/// JSON form is the document py-key-value writes for each entry in its file
/// and Redis stores, so a store that keeps entries outside the process can
/// share them with Python:
///
/// ```json
/// {"collection": "c", "created_at": "2026-12-10T12:00:00.000000+00:00",
///  "expires_at": "2026-12-10T13:00:00.000000+00:00", "key": "k",
///  "value": {"client_id": "app"}, "version": 1}
/// ```
///
/// The file store leaves out `collection` and `key`, as Python's does, and
/// an entry that never expires has no `expires_at`.
#[derive(Clone, Debug, PartialEq)]
pub struct Entry {
    /// The collection, which the Redis document carries and the file
    /// document does not.
    pub collection: Option<String>,
    /// The key, which the Redis document carries and the file document
    /// does not.
    pub key: Option<String>,
    /// The stored value.
    pub value: Map<String, Value>,
    /// When the value was stored.  Python writes it on every entry, but
    /// reads an entry without one.
    pub created_at: Option<SystemTime>,
    /// When the value expires, or `None` when it never does.
    pub expires_at: Option<SystemTime>,
}

impl Entry {
    /// An entry for `value` stored at `now`, which expires after `ttl`.
    ///
    /// # Errors
    ///
    /// Returns [`StoreError::InvalidTtl`] when `ttl` is zero, or ends after
    /// the year 9999, the last that Python's `datetime` can hold.
    pub fn new(value: Map<String, Value>, ttl: Ttl, now: SystemTime) -> Result<Self, StoreError> {
        let expires_at = match ttl {
            Ttl::Never => None,
            Ttl::After(ttl) => Some(expiry(now, ttl)?),
        };
        Ok(Self {
            collection: None,
            key: None,
            value,
            created_at: Some(now),
            expires_at,
        })
    }

    /// Whether the entry has expired at `now`.  An entry expires at the
    /// instant of its `expires_at`, as in Python.
    pub fn is_expired(&self, now: SystemTime) -> bool {
        self.expires_at.is_some_and(|at| at <= now)
    }

    /// The entry's JSON document, with its members in the order Python's
    /// `json.dumps(sort_keys=True)` writes them.
    pub fn to_document(&self) -> String {
        let mut doc = Map::new();
        if let Some(collection) = &self.collection {
            doc.insert("collection".into(), collection.clone().into());
        }
        if let Some(created_at) = self.created_at {
            doc.insert("created_at".into(), time::format(created_at).into());
        }
        if let Some(expires_at) = self.expires_at {
            doc.insert("expires_at".into(), time::format(expires_at).into());
        }
        if let Some(key) = &self.key {
            doc.insert("key".into(), key.clone().into());
        }
        doc.insert("value".into(), Value::Object(self.value.clone()));
        doc.insert("version".into(), 1.into());
        Value::Object(doc).to_string()
    }

    /// Reads a py-key-value document.  As py-key-value does, it also accepts
    /// a value written as a string that holds a JSON object.
    ///
    /// # Errors
    ///
    /// Returns the reason when `document` is not an entry document.
    pub fn from_document(document: &[u8]) -> Result<Self, String> {
        let Ok(Value::Object(mut doc)) = serde_json::from_slice(document) else {
            return Err("it is not a JSON object".into());
        };
        let value = match doc.remove("value") {
            Some(Value::Object(value)) => value,
            Some(Value::String(text)) => match serde_json::from_str(&text) {
                Ok(Value::Object(value)) => value,
                _ => return Err("its value is a string that does not hold a JSON object".into()),
            },
            _ => return Err("its value is missing or not a JSON object".into()),
        };
        Ok(Self {
            collection: text_member(&mut doc, "collection")?,
            key: text_member(&mut doc, "key")?,
            value,
            created_at: time_member(&mut doc, "created_at")?,
            expires_at: time_member(&mut doc, "expires_at")?,
        })
    }
}

/// `now + ttl`, if `ttl` is not zero and the sum is a time Python can hold.
fn expiry(now: SystemTime, ttl: Duration) -> Result<SystemTime, StoreError> {
    match now.checked_add(ttl) {
        Some(at) if !ttl.is_zero() && at <= time::latest() => Ok(at),
        _ => Err(StoreError::InvalidTtl),
    }
}

fn text_member(doc: &mut Map<String, Value>, name: &str) -> Result<Option<String>, String> {
    match doc.remove(name) {
        None | Some(Value::Null) => Ok(None),
        Some(Value::String(text)) => Ok(Some(text)),
        Some(_) => Err(format!("its {name} is not a string")),
    }
}

fn time_member(doc: &mut Map<String, Value>, name: &str) -> Result<Option<SystemTime>, String> {
    text_member(doc, name)?
        .map(|text| time::parse(&text).ok_or(format!("its {name} is not an ISO 8601 time")))
        .transpose()
}

#[cfg(test)]
mod tests {
    use std::time::{Duration, SystemTime, UNIX_EPOCH};

    use rstest::rstest;
    use serde_json::{Map, Value, json};

    use super::{Entry, Ttl};
    use crate::store::StoreError;

    fn noon() -> SystemTime {
        UNIX_EPOCH + Duration::from_hours(499_140)
    }

    fn object(value: Value) -> Map<String, Value> {
        serde_json::from_value(value).unwrap()
    }

    #[test]
    fn writes_the_redis_document() {
        let mut entry = Entry::new(
            object(json!({"b": 1, "a": "ключ"})),
            Duration::from_secs(3600).into(),
            noon(),
        )
        .unwrap();
        entry.collection = Some("c".into());
        entry.key = Some("k".into());
        assert_eq!(
            entry.to_document(),
            r#"{"collection":"c","created_at":"2026-12-10T12:00:00.000000+00:00","expires_at":"2026-12-10T13:00:00.000000+00:00","key":"k","value":{"a":"ключ","b":1},"version":1}"#
        );
    }

    #[test]
    fn an_entry_that_never_expires_has_no_expiry() {
        let entry = Entry::new(Map::new(), Ttl::Never, noon()).unwrap();
        assert_eq!(
            entry.to_document(),
            r#"{"created_at":"2026-12-10T12:00:00.000000+00:00","value":{},"version":1}"#
        );
        assert!(
            !entry.is_expired(SystemTime::UNIX_EPOCH + Duration::from_secs(u32::MAX.into()) * 100)
        );
    }

    #[rstest]
    #[case::zero(Duration::ZERO)]
    #[case::past_python(Duration::from_hours(9_000 * 365 * 24))]
    #[case::past_system_time(Duration::MAX)]
    fn rejects_a_ttl(#[case] ttl: Duration) {
        let err = Entry::new(Map::new(), Ttl::After(ttl), noon()).unwrap_err();
        assert!(matches!(err, StoreError::InvalidTtl));
    }

    #[test]
    fn expires_at_the_instant_of_its_expiry() {
        let entry = Entry::new(Map::new(), Duration::from_secs(1).into(), noon()).unwrap();
        assert!(!entry.is_expired(noon() + Duration::from_millis(999)));
        assert!(entry.is_expired(noon() + Duration::from_secs(1)));
    }

    #[test]
    fn reads_what_it_writes() {
        let mut entry = Entry::new(
            object(json!({"n": [1, 2.5, null]})),
            Duration::from_secs(60).into(),
            noon(),
        )
        .unwrap();
        entry.collection = Some("c".into());
        entry.key = Some("k".into());
        assert_eq!(
            Entry::from_document(entry.to_document().as_bytes()),
            Ok(entry)
        );
    }

    #[test]
    fn reads_python_documents() {
        let doc = br#"{"created_at": "2026-12-10T12:00:00+00:00", "expires_at": null, "value": "{\"a\": 1}", "version": 1}"#;
        let entry = Entry::from_document(doc).unwrap();
        assert_eq!(entry.value, object(json!({"a": 1})));
        assert_eq!(
            (entry.created_at, entry.expires_at, entry.key),
            (Some(noon()), None, None)
        );
    }

    #[test]
    fn writes_only_the_times_it_has() {
        let entry = Entry::from_document(br#"{"value": {}}"#).unwrap();
        assert_eq!(entry.to_document(), r#"{"value":{},"version":1}"#);
    }

    #[rstest]
    #[case::not_json(&b"{"[..], "it is not a JSON object")]
    #[case::array(&b"[]"[..], "it is not a JSON object")]
    #[case::no_value(&br#"{"version": 1}"#[..], "its value is missing or not a JSON object")]
    #[case::list_value(&br#"{"value": [1]}"#[..], "its value is missing or not a JSON object")]
    #[case::string_value(&br#"{"value": "[1]"}"#[..], "its value is a string that does not hold a JSON object")]
    #[case::number_key(&br#"{"value": {}, "key": 1}"#[..], "its key is not a string")]
    #[case::bad_time(&br#"{"value": {}, "expires_at": "soon"}"#[..], "its expires_at is not an ISO 8601 time")]
    fn rejects_a_document(#[case] doc: &[u8], #[case] reason: &str) {
        assert_eq!(Entry::from_document(doc), Err(reason.to_owned()));
    }
}
