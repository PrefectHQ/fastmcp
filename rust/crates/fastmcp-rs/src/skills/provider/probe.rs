//! Counts the scans a provider runs, so tests can check how many ran and
//! how many ran at once.

use std::sync::atomic::{AtomicUsize, Ordering};

#[derive(Debug, Default)]
pub(super) struct Scans {
    total: AtomicUsize,
    active: AtomicUsize,
    peak: AtomicUsize,
}

/// Ends the scan it counts when dropped.
pub(super) struct Counted<'a>(&'a Scans);

impl Scans {
    pub(super) fn enter(&self) -> Counted<'_> {
        self.total.fetch_add(1, Ordering::SeqCst);
        let active = self.active.fetch_add(1, Ordering::SeqCst) + 1;
        self.peak.fetch_max(active, Ordering::SeqCst);
        Counted(self)
    }

    pub(super) fn total(&self) -> usize {
        self.total.load(Ordering::SeqCst)
    }

    pub(super) fn peak(&self) -> usize {
        self.peak.load(Ordering::SeqCst)
    }
}

impl Drop for Counted<'_> {
    fn drop(&mut self) {
        self.0.active.fetch_sub(1, Ordering::SeqCst);
    }
}
