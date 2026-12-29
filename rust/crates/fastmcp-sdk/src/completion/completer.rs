//! The completers a prompt or resource template holds.

use std::{collections::BTreeMap, panic::AssertUnwindSafe, sync::Arc};

use futures::{FutureExt, future::BoxFuture};

use super::{Completion, CompletionRequest, IntoCompletion};
use crate::{
    Context,
    middleware::{RequestError, Subject},
};

/// One argument's completer.
pub(crate) type Completer = Arc<
    dyn Fn(Context, CompletionRequest) -> BoxFuture<'static, Result<Completion, RequestError>>
        + Send
        + Sync,
>;

/// Wraps `function` as a completer.  A panic in it is an error of the
/// request: rmcp does not catch panics in handlers, and the dispatcher's
/// guard would answer with a less specific error.
pub(crate) fn completer<F, Fut, R>(function: F) -> Completer
where
    F: Fn(Context, CompletionRequest) -> Fut + Send + Sync + 'static,
    Fut: Future<Output = R> + Send + 'static,
    R: IntoCompletion,
{
    let function = Arc::new(function);
    Arc::new(move |ctx, request| {
        let function = Arc::clone(&function);
        let call = async move { function(ctx, request).await.into_completion() };
        AssertUnwindSafe(call).catch_unwind().map(recover).boxed()
    })
}

fn recover(
    outcome: std::thread::Result<Result<Completion, RequestError>>,
) -> Result<Completion, RequestError> {
    outcome.unwrap_or_else(|_| Err(RequestError::new(Subject::Request.masked(""))))
}

/// The completers of one component, by the name of the argument each
/// completes.
#[derive(Clone, Default)]
pub(crate) struct Completers(BTreeMap<String, Completer>);

impl Completers {
    /// Completes `argument` with `completer`, in place of an earlier one.
    pub(crate) fn insert(&mut self, argument: String, completer: Completer) {
        self.0.insert(argument, completer);
    }

    pub(crate) fn get(&self, argument: &str) -> Option<Completer> {
        self.0.get(argument).cloned()
    }

    pub(crate) fn is_empty(&self) -> bool {
        self.0.is_empty()
    }

    /// The names of the arguments that have a completer but are not in
    /// `declared`.
    pub(crate) fn undeclared<'a>(&'a self, declared: &[&str]) -> Vec<&'a str> {
        let names = self.0.keys().map(String::as_str);
        names.filter(|name| !declared.contains(name)).collect()
    }
}

/// The completer of a whole server, which answers the requests that no
/// component's completer answers.
#[derive(Clone, Default)]
pub(crate) struct Fallback(Option<Completer>);

impl Fallback {
    pub(crate) fn new(completer: Completer) -> Self {
        Self(Some(completer))
    }

    pub(crate) fn is_set(&self) -> bool {
        self.0.is_some()
    }

    pub(crate) fn get(&self) -> Option<Completer> {
        self.0.clone()
    }
}

impl std::fmt::Debug for Fallback {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_tuple("Fallback").field(&self.is_set()).finish()
    }
}
