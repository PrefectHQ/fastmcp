//! The server's lifespan: its extensions start before the first transport
//! serves it and stop after the last one stops.
//!
//! The lifespan is counted, as Python `FastMCP`'s is: stdio, HTTP, an
//! in-memory client, and an application that embeds the HTTP service each
//! hold a [`Running`], and the extensions run while any of them does.

use std::{
    fmt,
    sync::atomic::{AtomicBool, Ordering},
    time::Duration,
};

use tokio::sync::{Mutex, RwLock};

use super::{FastMCP, ServerHandle};
use crate::{Error, extension::Entry, middleware::RequestError};

tokio::task_local! {
    static IN_PROCESS: Vec<ServerHandle>;
}

/// Logged on the first request to a server that has an application's
/// extensions and has never started its lifespan, as when an application
/// serves [`FastMCP::http_service`] without calling [`FastMCP::start`].
pub(crate) const NOT_STARTED_WARNING: &str = "the server has extensions but its lifespan has never started, so their start never ran; call FastMCP::start before serving http_service";

/// How many holders the lifespan has, and the extensions it started.
#[derive(Default)]
pub(crate) struct Lifespan {
    state: Mutex<State>,
    /// Set once the lifespan has started.
    ever_started: AtomicBool,
    /// Set once a request has checked for a lifespan that never started.
    checked: AtomicBool,
    /// Set when the last holder leaves, and cleared when a start joins.
    /// A server that never started is not stopped.
    stopped: AtomicBool,
    /// A call holds a reader from admission through its final poll. Shutdown
    /// takes the writer before stopping any extension the call could use.
    calls: RwLock<()>,
}

#[derive(Default)]
struct State {
    holders: usize,
    /// The extensions that have started and not stopped, in the order they
    /// started.  Each is recorded as soon as it starts, so that a start or
    /// a stop that its caller cancels part way leaves a true record.
    started: Vec<Entry>,
}

impl fmt::Debug for Lifespan {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Lifespan").finish_non_exhaustive()
    }
}

impl ServerHandle {
    pub(crate) async fn in_process<T>(
        &self,
        call: impl Future<Output = Result<T, RequestError>>,
    ) -> Result<T, RequestError> {
        let permit = (!self.calling()).then(|| self.shared.lifespan.calls.try_read());
        if permit.as_ref().is_some_and(Result::is_err) || self.stopped() {
            return Err(RequestError::new("the server has shut down"));
        }
        self.with_call(call).await
    }

    fn calling(&self) -> bool {
        IN_PROCESS
            .try_with(|active| {
                active
                    .iter()
                    .any(|server| std::sync::Arc::ptr_eq(&server.shared, &self.shared))
            })
            .unwrap_or(false)
    }

    /// Either the in-process reader or the background worker already owns
    /// this call. Nested calls must not wait for another shutdown permit.
    pub(crate) async fn with_call<F: Future>(&self, call: F) -> F::Output {
        let mut active = IN_PROCESS.try_with(Clone::clone).unwrap_or_default();
        active.push(self.clone());
        IN_PROCESS.scope(active, call).await
    }

    async fn drain_and_stop(&self, started: &mut Vec<Entry>) {
        let _exclusive = self.shared.lifespan.calls.write().await;
        stop_all(started, STOP_TIMEOUT).await;
    }

    /// Starts the lifespan, or joins it when it is already running.
    ///
    /// When the caller cancels this part way, a task stops the extensions
    /// it started, unless another start has joined or replaced it by then.
    pub(crate) async fn start(&self) -> Result<Running, Error> {
        let mut state = self.shared.lifespan.state.lock().await;
        if state.holders == 0 {
            let cancelled = Cancelled::guard(self);
            // Extensions that a cancelled start left behind, which its
            // task has not stopped yet.
            if !state.started.is_empty() {
                self.drain_and_stop(&mut state.started).await;
            }
            let extensions = crate::providers::lifespan_entries(self);
            let started = start_all(self, extensions, &mut state.started).await;
            cancelled.disarm();
            started?;
        }
        state.holders += 1;
        self.shared.lifespan.stopped.store(false, Ordering::Release);
        self.shared
            .lifespan
            .ever_started
            .store(true, Ordering::Release);
        Ok(Running {
            server: self.clone(),
            stopped: false,
        })
    }

    /// Leaves the lifespan, and stops the extensions when this was its last
    /// holder.  `left` is set as the holder leaves, so that a caller that
    /// cancels this knows whether it still holds the lifespan.
    async fn leave(&self, left: &mut bool) {
        let mut state = self.shared.lifespan.state.lock().await;
        state.holders -= 1;
        *left = true;
        if state.holders == 0 {
            self.shared.lifespan.stopped.store(true, Ordering::Release);
            self.drain_and_stop(&mut state.started).await;
        }
    }

    /// Logs [`NOT_STARTED_WARNING`] the first time it is called, when the
    /// server has an application's extensions and its lifespan has never
    /// started.  Each new handler calls it; an embedded HTTP service makes
    /// one per request, and the application, not the service, starts the
    /// lifespan.
    pub(crate) fn warn_unless_started(&self) {
        let lifespan = &self.shared.lifespan;
        let first = !lifespan.checked.swap(true, Ordering::AcqRel);
        let never_started = !lifespan.ever_started.load(Ordering::Acquire);
        if first && never_started && self.extensions().have_lifespans() {
            tracing::warn!("{NOT_STARTED_WARNING}");
        }
    }

    /// Stops the extensions that a cancelled start or stop left behind,
    /// unless a later start holds the lifespan now.
    async fn stop_abandoned(&self) {
        let mut state = self.shared.lifespan.state.lock().await;
        if state.holders == 0 {
            // A first start that was cancelled never ran the lifespan, so it
            // leaves a server that never started as it was.
            let ever_started = self.shared.lifespan.ever_started.load(Ordering::Acquire);
            if ever_started {
                self.shared.lifespan.stopped.store(true, Ordering::Release);
            }
            self.drain_and_stop(&mut state.started).await;
        }
    }

    /// Serving the server again without a lifespan holder, as an embedded
    /// HTTP service does, leaves it no longer stopped.
    pub(crate) fn clear_stopped(&self) {
        self.shared.lifespan.stopped.store(false, Ordering::Release);
    }

    /// Whether the lifespan ran and its last holder has left, so that the
    /// extensions and providers a request uses are stopped.  In-process
    /// calls refuse to run then.
    pub(crate) fn stopped(&self) -> bool {
        self.shared.lifespan.stopped.load(Ordering::Acquire)
    }
}

/// Spawns [`ServerHandle::stop_abandoned`] when it is dropped before
/// [`disarm`](Self::disarm), which is what happens to a start or a stop
/// whose caller stops waiting for it.
struct Cancelled(Option<(ServerHandle, tokio::runtime::Handle)>);

impl Cancelled {
    fn guard(server: &ServerHandle) -> Self {
        let runtime = tokio::runtime::Handle::try_current().ok();
        Self(runtime.map(|runtime| (server.clone(), runtime)))
    }

    fn disarm(mut self) {
        self.0 = None;
    }
}

impl Drop for Cancelled {
    fn drop(&mut self) {
        if let Some((server, runtime)) = self.0.take() {
            drop(runtime.spawn(async move { server.stop_abandoned().await }));
        }
    }
}

/// Starts each extension in order, adding it to `started` once it has.
/// When one fails, stops those started, in reverse, and returns its error.
async fn start_all(
    server: &ServerHandle,
    extensions: Vec<Entry>,
    started: &mut Vec<Entry>,
) -> Result<(), Error> {
    for entry in extensions {
        if let Err(source) = entry.extension.start(server.clone()).await {
            stop_all(started, STOP_TIMEOUT).await;
            let identifier = entry.identifier().to_owned();
            return Err(Error::ExtensionStart { identifier, source });
        }
        started.push(entry);
    }
    Ok(())
}

/// How long the server waits for one extension's `stop` before it moves
/// on to the next, so that an extension that never stops cannot keep the
/// server from shutting down.
const STOP_TIMEOUT: Duration = Duration::from_secs(30);

/// Logged when an extension's `stop` runs past [`STOP_TIMEOUT`].
const STOP_TIMEOUT_WARNING: &str =
    "an extension did not stop within 30 seconds, so the server stopped waiting for it";

/// Stops each extension, in reverse order, waiting at most `timeout` for
/// each.  An extension leaves `started` when its stop begins, so a stop
/// cancelled part way leaves the rest recorded.
async fn stop_all(started: &mut Vec<Entry>, timeout: Duration) {
    while let Some(entry) = started.pop() {
        let stopped = tokio::time::timeout(timeout, entry.extension.stop()).await;
        if stopped.is_err() {
            tracing::warn!(extension = entry.identifier(), "{STOP_TIMEOUT_WARNING}");
        }
    }
}

/// Logged when a [`Running`] is dropped where no tokio runtime can stop
/// the extensions.
const DROPPED_WARNING: &str =
    "a Running was dropped outside a tokio runtime, so its extensions were not stopped";

/// A hold on a server's lifespan, from [`FastMCP::start`].  The server's
/// extensions run until every hold is stopped.
///
/// Stop it with [`Running::stop`].  Dropping it stops it on a task of the
/// current tokio runtime instead, without waiting.
#[must_use = "the extensions stop when the last Running stops"]
pub struct Running {
    server: ServerHandle,
    stopped: bool,
}

impl fmt::Debug for Running {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Running").finish_non_exhaustive()
    }
}

impl Running {
    /// Leaves the lifespan, and waits for the extensions to stop when this
    /// was the last hold. An in-process handler stopping its own server
    /// schedules the stop on another task so the handler can return.
    ///
    /// A caller that stops waiting, such as a `select!` that another branch
    /// wins, does not cut the stop short: a task finishes it.
    pub async fn stop(mut self) {
        // Waiting here would wait for this very call. Let Drop schedule the
        // stop on a separate task, which can wait for the handler to return.
        if self.server.calling() {
            return;
        }
        let cancelled = Cancelled::guard(&self.server);
        self.server.leave(&mut self.stopped).await;
        cancelled.disarm();
    }
}

impl Drop for Running {
    fn drop(&mut self) {
        if self.stopped {
            return;
        }
        let server = self.server.clone();
        if let Ok(runtime) = tokio::runtime::Handle::try_current() {
            drop(runtime.spawn(async move { server.leave(&mut false).await }));
        } else {
            tracing::warn!("{DROPPED_WARNING}");
        }
    }
}

impl FastMCP {
    /// Starts the server's lifespan: each extension's
    /// [`start`](crate::extension::ServerExtension::start), in registration
    /// order.  When the lifespan is already running, this joins it.
    ///
    /// The `run_*` and `serve_*` methods and the in-memory client do this
    /// themselves.  An application that mounts
    /// [`http_service`](Self::http_service) calls it before it serves and
    /// calls [`Running::stop`] after.
    ///
    /// # Errors
    ///
    /// Returns [`Error::InvalidExtension`] when the extensions cannot be
    /// served together, and [`Error::ExtensionStart`] when one fails to
    /// start, after stopping those that started.
    pub async fn start(&self) -> Result<Running, Error> {
        self.handle().extensions().check()?;
        self.handle().mark_serving();
        self.handle().start().await
    }
}

#[cfg(test)]
pub(crate) mod tests;
