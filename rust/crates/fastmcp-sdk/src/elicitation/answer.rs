//! [`Context::input_response`]: the client's answer to any kind of input
//! request.

#![expect(
    deprecated,
    reason = "2026-07-28 deprecates sampling and roots, which a client can still answer"
)]

use serde::de::DeserializeOwned;

use super::round;
use crate::{
    Context,
    protocol::{CreateMessageResult, ElicitResult, ListRootsResult},
};

mod sealed {
    pub trait Sealed {}
}

/// A result a client sends for a request that asked it for input:
/// [`ElicitResult`] for an elicitation, [`CreateMessageResult`] for a
/// sampling request, and [`ListRootsResult`] for a roots request.  Only
/// those three implement it.
pub trait InputAnswer: DeserializeOwned + sealed::Sealed {}

impl sealed::Sealed for ElicitResult {}
impl sealed::Sealed for CreateMessageResult {}
impl sealed::Sealed for ListRootsResult {}
impl InputAnswer for ElicitResult {}
impl InputAnswer for CreateMessageResult {}
impl InputAnswer for ListRootsResult {}

impl Context {
    /// The client's answer to the input request `key`, read as `R`, from
    /// this round or an earlier one.  It is `None` when the client has not
    /// answered `key`, and when its answer is not an `R`, such as a roots
    /// result where a sampling result was asked for.
    ///
    /// [`Context::elicit`] reads its own answers.  Use this one for the
    /// requests it does not build: a sampling request or a roots request
    /// that the handler sent with [`InputRequired::new`], or an elicitation
    /// it built itself.  A handler that gets `None` asks again.
    ///
    /// An answer is kept from the round that received it, so a handler that
    /// asks for several things over several rounds still sees the earlier
    /// answers.
    ///
    /// [`InputRequired::new`]: super::InputRequired::new
    pub fn input_response<R: InputAnswer>(&self, key: &str) -> Option<R> {
        let answer = round(self).read(key)?;
        serde_json::from_value(answer).ok()
    }
}
