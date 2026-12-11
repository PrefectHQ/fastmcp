//! Test support shared by the module's unit tests: a transport that serves
//! scripted responses in place of the network, a clock the test moves,
//! and a `tracing` subscriber that records what the module logs.

use std::{
    collections::{HashMap, VecDeque},
    fmt::{self, Write as _},
    sync::{Arc, Mutex, PoisonError},
};

use fastmcp_auth::ssrf;
use http::{HeaderMap, HeaderName, HeaderValue};
use serde_json::Value;
use tokio::sync::{Semaphore, watch};
use tracing::{
    Event, Metadata, Subscriber,
    field::{Field, Visit},
    span,
};

use super::{
    clock::Clock,
    fetcher::{Fetched, Pending, Transport},
};

/// What the fake transport answers one request with.
#[derive(Clone, Debug)]
pub(super) enum Reply {
    Respond(u16, Vec<(&'static str, String)>, Vec<u8>),
    Fail(ssrf::Error),
    /// Waits for a permit from the semaphore, then answers.
    Held(Arc<Semaphore>, Box<Reply>),
    /// Never answers.
    Hang,
}

impl Reply {
    /// A 200 with `document` as its body and `headers`.
    pub(super) fn json(document: &Value, headers: &[(&'static str, &str)]) -> Self {
        let headers = headers
            .iter()
            .map(|(name, value)| (*name, (*value).to_owned()))
            .collect();
        Self::Respond(200, headers, document.to_string().into_bytes())
    }

    pub(super) fn status(status: u16, headers: &[(&'static str, &str)]) -> Self {
        let headers = headers
            .iter()
            .map(|(name, value)| (*name, (*value).to_owned()))
            .collect();
        Self::Respond(status, headers, Vec::new())
    }
}

/// A request the fake transport received.
#[derive(Clone, Debug, PartialEq)]
pub(super) struct Request {
    pub(super) url: String,
    pub(super) headers: Vec<(String, String)>,
    pub(super) statuses: Vec<u16>,
}

/// Serves scripted replies, in order, for each URL; the last one repeats.
#[derive(Debug)]
pub(super) struct FakeTransport {
    replies: Mutex<HashMap<String, VecDeque<Reply>>>,
    requests: Mutex<Vec<Request>>,
    count: watch::Sender<usize>,
}

impl Default for FakeTransport {
    fn default() -> Self {
        Self {
            replies: Mutex::default(),
            requests: Mutex::default(),
            count: watch::Sender::new(0),
        }
    }
}

impl FakeTransport {
    pub(super) fn serve(&self, url: &str, reply: Reply) {
        let mut replies = self.replies.lock().unwrap();
        replies.entry(url.to_owned()).or_default().push_back(reply);
    }

    pub(super) fn requests(&self) -> Vec<Request> {
        self.requests.lock().unwrap().clone()
    }

    /// Waits until `n` requests have arrived.
    pub(super) async fn received(&self, n: usize) {
        self.count
            .subscribe()
            .wait_for(|count| *count >= n)
            .await
            .unwrap();
    }

    fn next(&self, url: &str) -> Reply {
        let mut replies = self.replies.lock().unwrap();
        let queue = replies.get_mut(url).unwrap();
        if queue.len() > 1 {
            queue.pop_front().unwrap()
        } else {
            queue[0].clone()
        }
    }
}

fn answer(reply: Reply) -> Pending<'static> {
    Box::pin(async move {
        match reply {
            Reply::Respond(status, pairs, body) => {
                let headers = pairs
                    .into_iter()
                    .map(|(name, value)| {
                        (
                            HeaderName::from_static(name),
                            HeaderValue::from_str(&value).unwrap(),
                        )
                    })
                    .fold(HeaderMap::new(), |mut map, (name, value)| {
                        map.append(name, value);
                        map
                    });
                Ok(Fetched::new(status, headers, body))
            }
            Reply::Fail(error) => Err(error),
            Reply::Held(gate, inner) => {
                gate.acquire().await.unwrap().forget();
                answer(*inner).await
            }
            Reply::Hang => std::future::pending().await,
        }
    })
}

impl Transport for FakeTransport {
    fn get<'a>(&'a self, url: &'a str, headers: &'a HeaderMap, statuses: &'a [u16]) -> Pending<'a> {
        let headers = headers
            .iter()
            .map(|(n, v)| (n.to_string(), v.to_str().unwrap().to_owned()))
            .collect();
        let request = Request {
            url: url.to_owned(),
            headers,
            statuses: statuses.to_vec(),
        };
        self.requests.lock().unwrap().push(request);
        let reply = self.next(url);
        self.count.send_modify(|count| *count += 1);
        answer(reply)
    }
}

/// A clock that stands still until the test moves it.
#[derive(Clone, Debug)]
pub(super) struct ManualClock(Arc<Mutex<f64>>);

impl ManualClock {
    pub(super) fn at(now: f64) -> Self {
        Self(Arc::new(Mutex::new(now)))
    }

    pub(super) fn advance(&self, seconds: f64) {
        *self.0.lock().unwrap() += seconds;
    }

    pub(super) fn clock(&self) -> Clock {
        let now = self.0.clone();
        Clock::from_fn(move || *now.lock().unwrap_or_else(PoisonError::into_inner))
    }
}

/// Records the message of each event on this thread until the guard
/// drops, with its other fields after it as `name=value`.
#[derive(Clone, Default)]
pub(super) struct Logs(Arc<Mutex<Vec<String>>>);

impl Logs {
    pub(super) fn capture() -> (Self, tracing::subscriber::DefaultGuard) {
        let logs = Self::default();
        let guard = tracing::subscriber::set_default(logs.clone());
        (logs, guard)
    }

    pub(super) fn messages(&self) -> Vec<String> {
        self.0.lock().unwrap().clone()
    }
}

struct Fields(String);

impl Visit for Fields {
    fn record_debug(&mut self, field: &Field, value: &dyn fmt::Debug) {
        if field.name() == "message" {
            self.0.insert_str(0, &format!("{value:?}"));
        } else {
            // Writing to a String cannot fail.
            _ = write!(self.0, " {}={value:?}", field.name());
        }
    }
}

impl Subscriber for Logs {
    /// Only this crate's events, so that the HTTP client's own logs do not
    /// show up in the messages.
    fn enabled(&self, metadata: &Metadata<'_>) -> bool {
        metadata.target().starts_with("fastmcp_oauth")
    }

    fn new_span(&self, _: &span::Attributes<'_>) -> span::Id {
        span::Id::from_u64(1)
    }

    fn record(&self, _: &span::Id, _: &span::Record<'_>) {}

    fn record_follows_from(&self, _: &span::Id, _: &span::Id) {}

    fn event(&self, event: &Event<'_>) {
        let mut fields = Fields(String::new());
        event.record(&mut fields);
        self.0.lock().unwrap().push(fields.0);
    }

    fn enter(&self, _: &span::Id) {}

    fn exit(&self, _: &span::Id) {}
}

#[cfg(test)]
mod tests {
    use super::Logs;

    #[test]
    fn events_inside_spans_are_recorded_with_their_fields() {
        let (logs, _guard) = Logs::capture();
        let span = tracing::info_span!("outer", n = 1);
        span.record("n", 2);
        span.follows_from(&tracing::info_span!("earlier"));
        span.in_scope(|| tracing::info!(client = "a", "hello"));
        assert_eq!(logs.messages(), ["hello client=\"a\""]);
    }
}
