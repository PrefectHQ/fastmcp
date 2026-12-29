//! Which attempts of a tool call still have blocking work running.
//!
//! Dropping a call's future stops it at its next `.await`, but a closure on
//! tokio's blocking pool runs to the end.  Middleware that starts another
//! attempt of the same call, such as a retry, asks here whether an earlier
//! attempt is still running, so one client call never runs the tool twice
//! at once.

use std::sync::{
    Arc, Mutex,
    atomic::{AtomicUsize, Ordering},
};

use crate::Context;

tokio::task_local! {
    /// The count of blocking closures that the current attempt started and
    /// that have not finished.
    static RUNNING: Arc<AtomicUsize>;
}

/// The attempts of one request, which its contexts share.
#[derive(Clone, Default)]
struct Attempts(Arc<Mutex<Vec<Arc<AtomicUsize>>>>);

/// Runs `call` with a count of its blocking work, and registers the count
/// with the request of `ctx`.
pub(crate) fn tracked<T>(ctx: &Context, call: impl Future<Output = T>) -> impl Future<Output = T> {
    let running = Arc::new(AtomicUsize::new(0));
    let attempts = ctx.get::<Attempts>().unwrap_or_else(|| {
        let attempts = Attempts::default();
        ctx.insert_internal(attempts.clone());
        attempts
    });
    // Nothing panics while the lock is held, so it is never poisoned.
    attempts.0.lock().iter_mut().for_each(|all| {
        all.retain(|attempt| attempt.load(Ordering::SeqCst) > 0);
        all.push(Arc::clone(&running));
    });
    RUNNING.scope(running, call)
}

/// Whether blocking work that an earlier attempt of this request's call
/// started is still running.
pub(crate) fn still_running(ctx: &Context) -> bool {
    ctx.get::<Attempts>().is_some_and(|attempts| {
        attempts
            .0
            .lock()
            .is_ok_and(|all| all.iter().any(|attempt| attempt.load(Ordering::SeqCst) > 0))
    })
}

/// `work`, counted as running for the current attempt from now until it
/// returns or panics.  Called on the task that runs the handler.
pub(crate) fn counted<T>(work: impl FnOnce() -> T + Send + 'static) -> impl FnOnce() -> T + Send {
    let running = begin();
    move || {
        let _done = running.map(Finished);
        work()
    }
}

/// Adds one to the current attempt's count, if there is one.  It is not
/// generic, so that every caller shares one copy of its branches.
fn begin() -> Option<Arc<AtomicUsize>> {
    let running = RUNNING.try_with(Arc::clone).ok();
    if let Some(running) = &running {
        running.fetch_add(1, Ordering::SeqCst);
    }
    running
}

/// Subtracts one from a count when dropped, so a panic in the work counts
/// as finishing it.
struct Finished(Arc<AtomicUsize>);

impl Drop for Finished {
    fn drop(&mut self) {
        self.0.fetch_sub(1, Ordering::SeqCst);
    }
}
