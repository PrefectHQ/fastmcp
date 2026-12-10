//! The providers against the fake identity provider in
//! `fastmcp_auth::testing`.  The tests share one binary because the fake
//! identity provider's request handler is compiled into each binary that
//! starts one, and coverage counts each copy on its own.

mod fake_idp;
mod introspection;
mod jwt;
mod remote;

use std::{
    pin::pin,
    task::{Context, Waker},
};

/// Polls `future` once and drops it, as a server does with a request
/// whose client hangs up, and returns whether it was still pending.
pub(crate) fn hang_up(future: impl Future) -> bool {
    let mut future = pin!(future);
    let mut context = Context::from_waker(Waker::noop());
    future.as_mut().poll(&mut context).is_pending()
}

/// The tasks alive on the current runtime.
pub(crate) fn tasks() -> usize {
    tokio::runtime::Handle::current()
        .metrics()
        .num_alive_tasks()
}
