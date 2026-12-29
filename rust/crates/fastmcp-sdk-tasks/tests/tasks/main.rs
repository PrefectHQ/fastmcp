//! End-to-end task behavior across transports and worker lifecycles.

#![expect(clippy::unwrap_used, reason = "a failed call fails the test")]

mod calls;
mod harness;
mod injected;
mod input;
mod lifespan;
mod limits;
mod mounts;
mod polling;
mod queued;
mod recovery;
mod validation;
