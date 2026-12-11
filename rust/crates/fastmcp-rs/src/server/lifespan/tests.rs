use std::time::Duration;

use tokio::sync::mpsc;

use super::{DROPPED_WARNING, Lifespan, STOP_TIMEOUT_WARNING, stop_all};
use crate::{
    Error, FastMCP, ServerHandle,
    client::Client,
    extension::{ServerExtension, StartError},
    server::logs::Logs,
};

/// An extension that reports each start and stop, and fails to start when
/// it is told to.
pub(crate) struct Recorder {
    pub(crate) name: &'static str,
    pub(crate) fails: bool,
    pub(crate) events: mpsc::UnboundedSender<String>,
}

impl ServerExtension for Recorder {
    fn identifier(&self) -> &str {
        self.name
    }

    fn start(&self, server: ServerHandle) -> impl Future<Output = Result<(), StartError>> + Send {
        self.events
            .send(format!("start {} on {}", self.name, server.name()))
            .unwrap();
        let result = if self.fails { Err("no".into()) } else { Ok(()) };
        std::future::ready(result)
    }

    async fn stop(&self) {
        self.events.send(format!("stop {}", self.name)).unwrap();
    }
}

/// A server with one recorder, and the receiver of its events.
pub(crate) fn recorded() -> (FastMCP, mpsc::UnboundedReceiver<String>) {
    let (events, received) = mpsc::unbounded_channel();
    let recorder = Recorder {
        name: "test.example/recorder",
        fails: false,
        events,
    };
    (FastMCP::new("s").extension(recorder), received)
}

/// The events received so far.
pub(crate) fn drain(received: &mut mpsc::UnboundedReceiver<String>) -> Vec<String> {
    std::iter::from_fn(|| received.try_recv().ok()).collect()
}

#[tokio::test]
async fn the_lifespan_runs_once_while_any_holder_runs() {
    let (mcp, mut received) = recorded();

    let first = mcp.start().await.unwrap();
    let second = mcp.clone().start().await.unwrap();
    first.stop().await;
    let while_held = drain(&mut received);
    second.stop().await;

    assert_eq!(
        (while_held, drain(&mut received)),
        (
            vec!["start test.example/recorder on s".to_owned()],
            vec!["stop test.example/recorder".to_owned()]
        )
    );
}

#[tokio::test]
async fn a_failed_start_stops_the_extensions_already_started() {
    let (events, mut received) = mpsc::unbounded_channel();
    let recorder = |name, fails| Recorder {
        name,
        fails,
        events: events.clone(),
    };
    let mcp = FastMCP::new("s")
        .extension(recorder("test.example/a", false))
        .extension(recorder("test.example/b", false))
        .extension(recorder("test.example/c", true))
        .extension(recorder("test.example/d", false));

    let error = mcp.start().await.unwrap_err();

    assert!(
        matches!(&error, Error::ExtensionStart { identifier, .. } if identifier == "test.example/c")
    );
    assert_eq!(
        error.to_string(),
        "extension test.example/c failed to start: no"
    );
    assert_eq!(
        drain(&mut received),
        [
            "start test.example/a on s",
            "start test.example/b on s",
            "start test.example/c on s",
            "stop test.example/b",
            "stop test.example/a"
        ]
    );
}

#[tokio::test]
async fn an_in_memory_client_runs_inside_the_lifespan() {
    let (mcp, mut received) = recorded();

    let client = Client::connect(&mcp).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(
        drain(&mut received),
        [
            "start test.example/recorder on s",
            "stop test.example/recorder"
        ]
    );
}

#[tokio::test]
async fn dropping_a_running_stops_the_lifespan() {
    let (mcp, mut received) = recorded();
    let running = mcp.start().await.unwrap();

    drop(running);

    assert_eq!(
        (received.recv().await, received.recv().await),
        (
            Some("start test.example/recorder on s".to_owned()),
            Some("stop test.example/recorder".to_owned())
        )
    );
}

#[test]
fn dropping_a_running_outside_a_runtime_warns() {
    let (mcp, mut received) = recorded();
    let runtime = tokio::runtime::Builder::new_current_thread()
        .build()
        .unwrap();
    let running = runtime.block_on(mcp.start()).unwrap();
    drop(runtime);
    let (logs, _guard) = Logs::capture();

    drop(running);

    assert_eq!(logs.messages(), [DROPPED_WARNING]);
    assert_eq!(drain(&mut received), ["start test.example/recorder on s"]);
}

#[tokio::test]
async fn debug_output_names_the_types() {
    let (mcp, _received) = recorded();
    let running = mcp.start().await.unwrap();

    let names = (format!("{running:?}"), format!("{:?}", Lifespan::default()));
    running.stop().await;

    assert_eq!(
        names,
        ("Running { .. }".to_owned(), "Lifespan { .. }".to_owned())
    );
}

/// An extension whose `stop` never finishes.
struct Stuck;

impl ServerExtension for Stuck {
    fn identifier(&self) -> &'static str {
        "test.example/stuck"
    }

    fn stop(&self) -> impl Future<Output = ()> + Send {
        std::future::pending()
    }
}

#[tokio::test]
async fn an_extension_that_does_not_stop_in_time_is_left_behind() {
    let (mcp, mut received) = recorded();
    let mcp = mcp.extension(Stuck);
    let mut started = mcp.handle().extensions().list().to_vec();
    let (logs, _guard) = Logs::capture();

    stop_all(&mut started, Duration::ZERO).await;

    assert_eq!(logs.messages(), [STOP_TIMEOUT_WARNING]);
    assert_eq!(drain(&mut received), ["stop test.example/recorder"]);
}

mod cancel;

/// An extension whose `stop` panics.
struct PanicsOnStop;

impl ServerExtension for PanicsOnStop {
    fn identifier(&self) -> &'static str {
        "test.example/panics"
    }

    async fn stop(&self) {
        tokio::task::yield_now().await;
        panic!("the stop failed")
    }
}

#[tokio::test]
#[should_panic(expected = "the stop failed")]
async fn a_panic_in_an_extension_stop_reaches_the_caller() {
    let running = FastMCP::new("s").extension(PanicsOnStop).start().await;

    running.unwrap().stop().await;
}

#[tokio::test]
async fn an_extension_registered_after_the_start_is_refused() {
    let (mcp, mut received) = recorded();
    let running = mcp.start().await.unwrap();

    let _ = mcp.clone().extension(Stuck);
    running.stop().await;

    assert_eq!(
        (
            mcp.handle().extensions().list().len(),
            drain(&mut received).len()
        ),
        (1, 2)
    );
}

#[tokio::test]
async fn the_server_is_stopped_once_its_last_holder_leaves_until_it_starts_again() {
    let (mcp, _received) = recorded();
    let handle = mcp.handle();
    let running = mcp.start().await.unwrap();
    let while_running = handle.stopped();
    running.stop().await;
    let stopped = handle.stopped();
    let again = mcp.start().await.unwrap();
    let restarted = !handle.stopped();
    again.stop().await;

    assert_eq!((while_running, stopped, restarted), (false, true, true));
}

#[tokio::test]
async fn an_abandoned_first_start_leaves_a_server_that_never_started_unstopped() {
    let (mcp, _received) = recorded();
    let handle = mcp.handle();

    handle.stop_abandoned().await;

    assert!(!handle.stopped());
}

#[cfg(feature = "http-server")]
#[tokio::test]
async fn serving_an_http_service_without_a_holder_is_not_stopped() {
    let (mcp, _received) = recorded();
    let handle = mcp.handle();
    mcp.start().await.unwrap().stop().await;
    let stopped = handle.stopped();

    let _service = mcp.http_service().unwrap();

    assert_eq!((stopped, handle.stopped()), (true, false));
}
