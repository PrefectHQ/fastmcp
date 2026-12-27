//! Notifications from the client, which run through `on_message` and
//! `on_notification` and have nothing to answer.
//!
//! rmcp acts on a notification before it reaches the server, for example
//! by cancelling the request that `notifications/cancelled` names, so the
//! chain ends with nothing to do.

use std::{borrow::Cow, panic::AssertUnwindSafe, sync::Arc};

use futures::FutureExt;
use serde_json::Value;

use super::{
    Answer, DynMiddleware, Stack,
    next::{Continue, Message, MessageNext, Reply},
};
use crate::server::handler::Handler;

impl Handler {
    /// Runs a notification for `method` through the middleware.  A
    /// middleware's error or panic is logged, because a notification has
    /// no response to carry it.
    pub(crate) async fn notify(&self, method: impl Into<Cow<'static, str>>, params: Option<Value>) {
        let stack = self.frozen().server.read().middleware.clone();
        let message = Message::new(method, None, Box::new(params));
        let outcome = AssertUnwindSafe(step(stack, 0, Stage::Message, message)).catch_unwind();
        match outcome.await {
            Ok(Ok(_)) => {}
            Ok(Err(error)) => tracing::warn!(%error, "a middleware failed on a notification"),
            Err(_) => tracing::warn!("a middleware panicked on a notification"),
        }
    }
}

/// Which hook of a middleware runs next.
#[derive(Clone, Copy)]
enum Stage {
    Message,
    Notification,
}

/// The chain from one hook on.
struct Rest {
    stack: Stack,
    position: usize,
    stage: Stage,
}

impl Continue for Rest {
    fn run(&self, message: Message) -> Answer<'static, Reply> {
        step(self.stack.clone(), self.position, self.stage, message)
    }
}

/// Runs the hook at `position` and `stage`, or ends the chain.
fn step(stack: Stack, position: usize, stage: Stage, message: Message) -> Answer<'static, Reply> {
    let Some(middleware) = stack.get(position).map(Arc::clone) else {
        return std::future::ready(Ok(Reply(Box::new(())))).boxed();
    };
    let (position, after) = match stage {
        Stage::Message => (position, Stage::Notification),
        Stage::Notification => (position + 1, Stage::Message),
    };
    let next = MessageNext(Arc::new(Rest {
        stack,
        position,
        stage: after,
    }));
    async move { hook(&*middleware, stage, message, next).await }.boxed()
}

fn hook(
    middleware: &dyn DynMiddleware,
    stage: Stage,
    message: Message,
    next: MessageNext,
) -> Answer<'_, Reply> {
    match stage {
        Stage::Message => middleware.on_message(message, next),
        Stage::Notification => middleware.on_notification(message, next),
    }
}
