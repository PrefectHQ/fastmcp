//! The wall clock that document lifetimes and assertion lifetimes are
//! measured against, as Python's `time.time()` gives it, which tests
//! replace so that a lifetime passes without waiting.

use std::{
    fmt,
    sync::Arc,
    time::{SystemTime, UNIX_EPOCH},
};

/// Returns the time now in seconds since the Unix epoch, with a fraction.
#[derive(Clone)]
pub(super) struct Clock(Arc<dyn Fn() -> f64 + Send + Sync>);

impl Clock {
    /// The system's clock.
    pub(super) fn system() -> Self {
        Self(Arc::new(|| {
            SystemTime::now()
                .duration_since(UNIX_EPOCH)
                .unwrap_or_default()
                .as_secs_f64()
        }))
    }

    /// A clock that reads `now`.
    #[cfg(test)]
    pub(super) fn from_fn(now: impl Fn() -> f64 + Send + Sync + 'static) -> Self {
        Self(Arc::new(now))
    }

    pub(super) fn now(&self) -> f64 {
        (self.0)()
    }
}

impl fmt::Debug for Clock {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("Clock")
    }
}

#[cfg(test)]
mod tests {
    use super::Clock;

    #[test]
    fn the_system_clock_reads_seconds_since_the_epoch() {
        let clock = Clock::system();
        assert!(clock.now() > 1_700_000_000.0, "{clock:?}");
    }
}
