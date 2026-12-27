//! A `tracing` subscriber that records event messages, for tests that check
//! what the server logs.

use std::{
    fmt,
    sync::{Arc, LazyLock, Mutex},
};

use tracing::{
    Event, Metadata, Subscriber,
    field::{Field, Visit},
    span,
};

#[derive(Clone, Default)]
pub(crate) struct Logs(Arc<Mutex<Vec<String>>>);

impl Logs {
    /// Records the events on this thread until the guard drops.
    pub(crate) fn capture() -> (Self, tracing::subscriber::DefaultGuard) {
        // With just one registered dispatcher, tracing caches the interest
        // of the thread that reaches a callsite first. Keep a second, silent
        // dispatcher registered so a thread without a subscriber cannot
        // disable a warning for the thread capturing it.
        static SILENT: LazyLock<tracing::Dispatch> =
            LazyLock::new(|| tracing::Dispatch::new(tracing::subscriber::NoSubscriber::new()));
        LazyLock::force(&SILENT);
        let logs = Self::default();
        let guard = tracing::subscriber::set_default(logs.clone());
        (logs, guard)
    }

    pub(crate) fn messages(&self) -> Vec<String> {
        self.0.lock().unwrap().clone()
    }
}

struct Message<'a>(&'a mut String);

impl Visit for Message<'_> {
    fn record_debug(&mut self, field: &Field, value: &dyn fmt::Debug) {
        if field.name() == "message" {
            *self.0 = format!("{value:?}");
        }
    }
}

impl Subscriber for Logs {
    fn enabled(&self, _: &Metadata<'_>) -> bool {
        true
    }

    fn new_span(&self, _: &span::Attributes<'_>) -> span::Id {
        span::Id::from_u64(1)
    }

    fn record(&self, _: &span::Id, _: &span::Record<'_>) {}

    fn record_follows_from(&self, _: &span::Id, _: &span::Id) {}

    fn event(&self, event: &Event<'_>) {
        let mut message = String::new();
        event.record(&mut Message(&mut message));
        self.0.lock().unwrap().push(message);
    }

    fn enter(&self, _: &span::Id) {}

    fn exit(&self, _: &span::Id) {}
}

#[cfg(test)]
mod tests {
    use super::Logs;

    fn warn(message: &str) {
        tracing::warn!("{message}");
    }

    #[test]
    fn capture_records_a_warning_first_emitted_on_another_thread() {
        let (logs, _guard) = Logs::capture();
        std::thread::spawn(|| warn("outside")).join().unwrap();

        warn("inside");

        assert_eq!(logs.messages(), ["inside"]);
    }

    #[test]
    fn events_inside_spans_are_recorded() {
        let (logs, _guard) = Logs::capture();
        let span = tracing::info_span!("outer", field = tracing::field::Empty);
        span.record("field", 1);
        span.follows_from(tracing::info_span!("other").id());

        span.in_scope(|| tracing::info!(extra = 2, "inside"));

        assert_eq!(logs.messages(), ["inside"]);
    }
}
