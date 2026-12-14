use std::{
    sync::{Arc, Mutex},
    time::Duration,
};

use fastmcp::CancellationToken;
use tokio::{
    sync::mpsc,
    time::{Instant, sleep},
};

use super::{Source, supervise};
use crate::{BoxError, EventFeed, EventLog, LogRead, MemoryLog, Record, log::SharedLog};

/// How a [`TestLog`] answers lease and position requests.
#[derive(Clone, Copy, Debug, PartialEq)]
enum Mode {
    Normal,
    Refuse,
    Fail,
    Hang,
    NoPosition,
}

/// A memory log whose lease and position answers a test switches.
#[derive(Clone)]
struct TestLog {
    inner: MemoryLog,
    mode: Arc<Mutex<Mode>>,
}

impl TestLog {
    fn new(mode: Mode) -> Self {
        Self {
            inner: MemoryLog::default(),
            mode: Arc::new(Mutex::new(mode)),
        }
    }

    fn set(&self, mode: Mode) {
        *self.mode.lock().unwrap() = mode;
    }

    fn mode(&self) -> Mode {
        *self.mode.lock().unwrap()
    }
}

impl EventLog for TestLog {
    async fn head(&self, name: &str) -> Result<String, BoxError> {
        self.inner.head(name).await
    }

    async fn append(&self, name: &str, record: Record) -> Result<(), BoxError> {
        self.inner.append(name, record).await
    }

    async fn read(&self, name: &str, cursor: &str, count: usize) -> Result<LogRead, BoxError> {
        self.inner.read(name, cursor, count).await
    }

    async fn wait(
        &self,
        name: &str,
        cursor: Option<&str>,
        timeout: Duration,
    ) -> Result<bool, BoxError> {
        self.inner.wait(name, cursor, timeout).await
    }

    async fn source_position(&self, source: &str) -> Result<Option<String>, BoxError> {
        if self.mode() == Mode::NoPosition {
            return Err("the position store is down".into());
        }
        self.inner.source_position(source).await
    }

    async fn save_source_position(&self, source: &str, position: &str) -> Result<(), BoxError> {
        self.inner.save_source_position(source, position).await
    }

    async fn hold_source(
        &self,
        source: &str,
        holder: &str,
        ttl: Duration,
    ) -> Result<bool, BoxError> {
        match self.mode() {
            Mode::Refuse => Ok(false),
            Mode::Fail => Err("the lease store is down".into()),
            Mode::Hang => std::future::pending().await,
            Mode::Normal | Mode::NoPosition => self.inner.hold_source(source, holder, ttl).await,
        }
    }
}

/// What one run of a source saw: when it started and the position it got.
type Started = (Instant, Option<String>);

/// A source that reports each start, saves the next position, and then
/// runs for `runs_for` before it returns, or fails when `fail` is set.
fn reporting(runs_for: Duration, fail: bool) -> (Source, mpsc::UnboundedReceiver<Started>) {
    let (tx, rx) = mpsc::unbounded_channel();
    let run = Arc::new(move |mut feed: EventFeed| {
        let tx = tx.clone();
        Box::pin(async move {
            let position = feed.position().map(str::to_owned);
            tx.send((Instant::now(), position.clone())).unwrap();
            let next = format!("{}+", position.unwrap_or_default());
            feed.save_position(next).await?;
            sleep(runs_for).await;
            if fail {
                return Err(BoxError::from("the upstream hung up"));
            }
            Ok(())
        }) as futures::future::BoxFuture<'static, Result<(), BoxError>>
    });
    let source = Source {
        name: "s".to_owned(),
        run,
    };
    (source, rx)
}

fn spawn(log: &TestLog, source: Source) -> CancellationToken {
    let cancel = CancellationToken::new();
    let shared: SharedLog = Arc::new(log.clone());
    tokio::spawn(supervise(shared, source, cancel.clone()));
    cancel
}

#[tokio::test(start_paused = true)]
async fn a_source_resumes_from_its_saved_position_after_a_backoff() {
    let log = TestLog::new(Mode::Normal);
    let (source, mut starts) = reporting(Duration::ZERO, false);
    let cancel = spawn(&log, source);

    let (first_at, first) = starts.recv().await.unwrap();
    let (second_at, second) = starts.recv().await.unwrap();
    let (third_at, third) = starts.recv().await.unwrap();
    cancel.cancel();

    assert_eq!(
        (
            first,
            second,
            third,
            second_at - first_at,
            third_at - second_at
        ),
        (
            None,
            Some("+".to_owned()),
            Some("++".to_owned()),
            Duration::from_secs(1),
            Duration::from_secs(2)
        )
    );
}

#[tokio::test(start_paused = true)]
async fn a_failed_source_restarts_too() {
    let log = TestLog::new(Mode::Normal);
    let (source, mut starts) = reporting(Duration::ZERO, true);
    let cancel = spawn(&log, source);

    let (first_at, _) = starts.recv().await.unwrap();
    let (second_at, second) = starts.recv().await.unwrap();
    cancel.cancel();

    assert_eq!(
        (second, second_at - first_at),
        (Some("+".to_owned()), Duration::from_secs(1))
    );
}

#[tokio::test(start_paused = true)]
async fn a_source_that_ran_a_healthy_while_backs_off_from_the_start() {
    let log = TestLog::new(Mode::Normal);
    let (source, mut starts) = reporting(Duration::from_secs(61), false);
    let cancel = spawn(&log, source);

    let (first_at, _) = starts.recv().await.unwrap();
    let (second_at, _) = starts.recv().await.unwrap();
    let (third_at, _) = starts.recv().await.unwrap();
    cancel.cancel();

    // Each run lasts 61 s, and the lease is renewed under it.
    assert_eq!(
        (second_at - first_at, third_at - second_at),
        (Duration::from_secs(62), Duration::from_secs(62))
    );
}

#[tokio::test(start_paused = true)]
async fn a_lease_another_holder_keeps_delays_the_source_until_it_lapses() {
    let log = TestLog::new(Mode::Normal);
    log.inner
        .hold_source("s", "other", Duration::from_secs(30))
        .await
        .unwrap();
    let started = Instant::now();
    let (source, mut starts) = reporting(Duration::ZERO, false);
    let cancel = spawn(&log, source);

    let (first_at, _) = starts.recv().await.unwrap();
    cancel.cancel();

    assert_eq!(first_at - started, Duration::from_secs(30));
}

#[rstest::rstest]
#[case::refused(Mode::Refuse)]
#[case::failed(Mode::Fail)]
#[case::hung(Mode::Hang)]
#[tokio::test(start_paused = true)]
async fn a_lost_lease_stops_the_source(#[case] mode: Mode) {
    let log = TestLog::new(Mode::Normal);
    let (source, mut starts) = reporting(Duration::from_secs(3600), false);
    let cancel = spawn(&log, source);
    let (first_at, _) = starts.recv().await.unwrap();

    log.set(mode);
    sleep(Duration::from_secs(60)).await;
    log.set(Mode::Normal);
    let (second_at, _) = starts.recv().await.unwrap();
    cancel.cancel();

    // The renewal at 10 s fails, so the source stops then, not after its
    // hour, and starts again once the lease answers.
    assert!(
        second_at - first_at < Duration::from_secs(120),
        "{:?}",
        second_at - first_at
    );
}

#[tokio::test(start_paused = true)]
async fn a_source_whose_position_cannot_be_read_does_not_start() {
    let log = TestLog::new(Mode::NoPosition);
    let (source, mut starts) = reporting(Duration::ZERO, false);
    let cancel = spawn(&log, source);

    sleep(Duration::from_secs(10)).await;
    let started = starts.try_recv().is_ok();
    log.set(Mode::Normal);
    let next = starts.recv().await.unwrap();
    cancel.cancel();

    assert_eq!((started, next.1), (false, None));
}

#[tokio::test]
async fn a_feed_shows_its_name() {
    let feed = EventFeed {
        name: "s".to_owned(),
        position: Some("p".to_owned()),
        log: Arc::new(MemoryLog::default()),
    };

    assert_eq!(
        (feed.name(), format!("{feed:?}")),
        (
            "s",
            r#"EventFeed { name: "s", position: Some("p"), .. }"#.to_owned()
        )
    );
}
