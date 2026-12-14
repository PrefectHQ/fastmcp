//! [`MemoryLog`], the default event log, which keeps events in this
//! process.

use std::{
    collections::{HashMap, VecDeque},
    sync::{Arc, Mutex, MutexGuard, PoisonError},
    time::Duration,
};

use tokio::{sync::watch, time::Instant};

use crate::{
    BoxError,
    log::{EventLog, LogEntry, LogRead, Record},
};

/// How many events per type [`MemoryLog::default`] keeps, as Python
/// `FastMCP`'s `emit_buffer` does.
pub const DEFAULT_BUFFER: usize = 1_000;

/// Keeps the last `max_events` events per type in this process, as Python
/// `FastMCP`'s `InMemoryEventLog` does.
///
/// Cursors belong to the process: after a restart, or on another replica,
/// a client's old cursor is answered from the start of the buffer, with
/// `truncated` set.  Clones share the log.
#[derive(Clone, Debug)]
pub struct MemoryLog {
    max_events: usize,
    state: Arc<Mutex<State>>,
}

#[derive(Debug, Default)]
struct State {
    buffers: HashMap<String, Buffer>,
    positions: HashMap<String, String>,
    leases: HashMap<String, (String, Instant)>,
}

#[derive(Debug)]
struct Buffer {
    epoch: String,
    entries: VecDeque<(u64, Record)>,
    next: u64,
    /// Carries `next`, so a wait sees every append after it subscribed.
    changed: watch::Sender<u64>,
}

impl Buffer {
    fn new() -> Self {
        Self {
            epoch: epoch(),
            entries: VecDeque::new(),
            next: 0,
            changed: watch::Sender::new(0),
        }
    }

    fn cursor(&self, position: u64) -> String {
        format!("{}-{position}", self.epoch)
    }

    /// The first position after `cursor`, and whether events were skipped.
    fn start(&self, cursor: &str) -> (u64, bool) {
        let oldest = self.entries.front().map_or(self.next, |(p, _)| *p);
        let position = cursor
            .rsplit_once('-')
            .filter(|(epoch, _)| *epoch == self.epoch)
            .and_then(|(_, raw)| raw.parse::<u64>().ok());
        match position {
            // A cursor from another process, after a restart or from another
            // replica, says nothing about this buffer: replay what it has,
            // as a gap.
            None => (oldest, true),
            Some(start) if start > self.next => (self.next, true),
            Some(start) if start < oldest => (oldest, true),
            Some(start) => (start, false),
        }
    }
}

/// A random 12-hex-digit epoch, so cursors of another process never match.
fn epoch() -> String {
    crate::wire::hex(&rand::random::<[u8; 6]>())
}

impl MemoryLog {
    /// A log that keeps the last `max_events` events of each type; at
    /// least one.
    pub fn new(max_events: usize) -> Self {
        Self {
            max_events: max_events.max(1),
            state: Arc::default(),
        }
    }

    fn state(&self) -> MutexGuard<'_, State> {
        // Every change to the state is one statement, so a panic cannot
        // leave it half done.
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    fn with_buffer<R>(&self, name: &str, f: impl FnOnce(&mut Buffer) -> R) -> R {
        let mut state = self.state();
        f(state
            .buffers
            .entry(name.to_owned())
            .or_insert_with(Buffer::new))
    }
}

impl Default for MemoryLog {
    fn default() -> Self {
        Self::new(DEFAULT_BUFFER)
    }
}

#[expect(
    clippy::unused_async_trait_impl,
    reason = "the memory log answers at once; the trait is async for logs on a network"
)]
impl EventLog for MemoryLog {
    async fn head(&self, name: &str) -> Result<String, BoxError> {
        Ok(self.with_buffer(name, |b| b.cursor(b.next)))
    }

    async fn append(&self, name: &str, record: Record) -> Result<(), BoxError> {
        let max = self.max_events;
        self.with_buffer(name, |b| {
            if b.entries.len() == max {
                b.entries.pop_front();
            }
            b.entries.push_back((b.next, record));
            b.next += 1;
            b.changed.send_replace(b.next);
        });
        Ok(())
    }

    async fn read(&self, name: &str, cursor: &str, count: usize) -> Result<LogRead, BoxError> {
        Ok(self.with_buffer(name, |b| {
            let (start, truncated) = b.start(cursor);
            let after = b.entries.iter().filter(|(p, _)| *p >= start);
            let entries: Vec<LogEntry> = after
                .clone()
                .take(count)
                .map(|(p, record)| LogEntry {
                    cursor: b.cursor(p + 1),
                    record: record.clone(),
                })
                .collect();
            let end = start + entries.len() as u64;
            LogRead {
                more: after.count() > entries.len(),
                entries,
                start: b.cursor(start),
                cursor: b.cursor(end),
                truncated,
            }
        }))
    }

    async fn wait(
        &self,
        name: &str,
        cursor: Option<&str>,
        timeout: Duration,
    ) -> Result<bool, BoxError> {
        // Subscribed before the comparison, so an append that lands in
        // between still wakes the wait below.
        let (mut changed, head) =
            self.with_buffer(name, |b| (b.changed.subscribe(), b.cursor(b.next)));
        if cursor.is_some_and(|cursor| cursor != head) {
            return Ok(true);
        }
        let woke = tokio::time::timeout(timeout, changed.changed()).await;
        Ok(matches!(woke, Ok(Ok(()))))
    }

    async fn source_position(&self, source: &str) -> Result<Option<String>, BoxError> {
        Ok(self.state().positions.get(source).cloned())
    }

    async fn save_source_position(&self, source: &str, position: &str) -> Result<(), BoxError> {
        self.state()
            .positions
            .insert(source.to_owned(), position.to_owned());
        Ok(())
    }

    async fn hold_source(
        &self,
        source: &str,
        holder: &str,
        ttl: Duration,
    ) -> Result<bool, BoxError> {
        let now = Instant::now();
        let mut state = self.state();
        let taken = state
            .leases
            .get(source)
            .is_some_and(|(current, until)| current != holder && *until > now);
        if !taken {
            // A lease past about 136 years is as good as forever, and adding
            // it cannot overflow the clock.
            let until = now + ttl.min(Duration::from_secs(u32::MAX.into()));
            state
                .leases
                .insert(source.to_owned(), (holder.to_owned(), until));
        }
        Ok(!taken)
    }
}

#[cfg(test)]
mod tests;
