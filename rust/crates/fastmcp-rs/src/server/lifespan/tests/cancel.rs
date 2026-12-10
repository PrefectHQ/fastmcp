//! A caller that stops waiting for `start` or `stop`, as a `select!` or a
//! timeout does, leaves the lifespan as if the call had finished or never
//! begun.

use std::sync::{
    Arc,
    atomic::{AtomicBool, Ordering},
};

use tokio::sync::{Notify, mpsc};

use super::{Recorder, drain};
use crate::{FastMCP, ServerHandle, extension::ServerExtension, extension::StartError};

/// An extension that reports its start and stop.  Its first start, or each
/// stop, tells `reached` and then waits: a start forever, and a stop until
/// `release`.
struct Waiting {
    events: mpsc::UnboundedSender<String>,
    reached: Arc<Notify>,
    release: Arc<Notify>,
    start_waits: AtomicBool,
    stop_waits: bool,
}

impl ServerExtension for Waiting {
    fn identifier(&self) -> &'static str {
        "test.example/waits"
    }

    async fn start(&self, _: ServerHandle) -> Result<(), StartError> {
        self.events.send("start waits".to_owned()).unwrap();
        if self.start_waits.swap(false, Ordering::SeqCst) {
            self.reached.notify_one();
            std::future::pending::<()>().await;
        }
        Ok(())
    }

    async fn stop(&self) {
        self.events.send("stop waits".to_owned()).unwrap();
        if self.stop_waits {
            self.reached.notify_one();
            self.release.notified().await;
        }
    }
}

struct Fixture {
    mcp: FastMCP,
    received: mpsc::UnboundedReceiver<String>,
    reached: Arc<Notify>,
    release: Arc<Notify>,
}

/// A server with a recorder and then a `Waiting`.
fn fixture(start_waits: bool, stop_waits: bool) -> Fixture {
    let (events, received) = mpsc::unbounded_channel();
    let (reached, release) = (Arc::default(), Arc::default());
    let recorder = Recorder {
        name: "test.example/recorder",
        fails: false,
        events: events.clone(),
    };
    let waits = Waiting {
        events,
        reached: Arc::clone(&reached),
        release: Arc::clone(&release),
        start_waits: AtomicBool::new(start_waits),
        stop_waits,
    };
    let mcp = FastMCP::new("s").extension(recorder).extension(waits);
    Fixture {
        mcp,
        received,
        reached,
        release,
    }
}

/// The next `count` events.
async fn next(received: &mut mpsc::UnboundedReceiver<String>, count: usize) -> Vec<String> {
    let mut events = Vec::new();
    for _ in 0..count {
        events.extend(received.recv().await);
    }
    events
}

#[tokio::test]
async fn a_cancelled_start_stops_the_extensions_it_started() {
    let Fixture {
        mcp,
        mut received,
        reached,
        ..
    } = fixture(true, false);

    tokio::select! {
        _ = mcp.start() => unreachable!("the second extension never starts"),
        () = reached.notified() => {}
    }
    let stopped = next(&mut received, 3).await;
    // A start waits for the task that stops them to finish.
    let restarted = mcp.start().await;

    assert_eq!(
        stopped,
        [
            "start test.example/recorder on s",
            "start waits",
            "stop test.example/recorder"
        ]
    );
    assert!(restarted.is_ok());
}

#[tokio::test]
async fn a_start_after_a_cancelled_one_starts_each_extension_once() {
    let Fixture {
        mcp,
        mut received,
        reached,
        ..
    } = fixture(true, false);
    tokio::select! {
        _ = mcp.start() => unreachable!("the second extension never starts"),
        () = reached.notified() => {}
    }

    let running = mcp.start().await.unwrap();
    // The task that the cancelled start spawned runs now, finds the
    // lifespan held, and leaves it alone.
    tokio::task::yield_now().await;
    let while_running = drain(&mut received);
    running.stop().await;

    assert_eq!(
        while_running,
        [
            "start test.example/recorder on s",
            "start waits",
            "stop test.example/recorder",
            "start test.example/recorder on s",
            "start waits"
        ]
    );
    assert_eq!(
        drain(&mut received),
        ["stop waits", "stop test.example/recorder"]
    );
}

#[tokio::test]
async fn a_cancelled_stop_still_stops_every_extension() {
    let Fixture {
        mcp,
        mut received,
        reached,
        release,
    } = fixture(false, true);
    let running = mcp.start().await.unwrap();

    tokio::select! {
        () = running.stop() => unreachable!("the stop waits for its release"),
        () = reached.notified() => {}
    }
    release.notify_one();
    let stopped = next(&mut received, 4).await;
    // A start waits for the task that stops them to finish.
    let restarted = mcp.start().await;

    assert_eq!(
        stopped,
        [
            "start test.example/recorder on s",
            "start waits",
            "stop waits",
            "stop test.example/recorder"
        ]
    );
    assert!(restarted.is_ok());
}
