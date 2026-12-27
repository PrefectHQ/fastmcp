//! Counts the scans a provider runs, so tests can check how many ran and
//! how many ran at once, and holds scans until a test lets them go.

use std::sync::{
    Condvar, Mutex, PoisonError,
    atomic::{AtomicUsize, Ordering},
};

#[derive(Debug, Default)]
pub(super) struct Scans {
    total: AtomicUsize,
    active: AtomicUsize,
    peak: AtomicUsize,
    held: Mutex<bool>,
    released: Condvar,
}

/// Ends the scan it counts when dropped.
pub(super) struct Counted<'a>(&'a Scans);

impl Scans {
    pub(super) fn enter(&self) -> Counted<'_> {
        self.total.fetch_add(1, Ordering::SeqCst);
        let active = self.active.fetch_add(1, Ordering::SeqCst) + 1;
        self.peak.fetch_max(active, Ordering::SeqCst);
        let held = self.held.lock().unwrap_or_else(PoisonError::into_inner);
        drop(
            self.released
                .wait_while(held, |held| *held)
                .unwrap_or_else(PoisonError::into_inner),
        );
        Counted(self)
    }

    /// Makes every scan that starts wait in `enter` until `release`.
    pub(super) fn hold(&self) {
        *self.held.lock().unwrap_or_else(PoisonError::into_inner) = true;
    }

    pub(super) fn release(&self) {
        *self.held.lock().unwrap_or_else(PoisonError::into_inner) = false;
        self.released.notify_all();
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
