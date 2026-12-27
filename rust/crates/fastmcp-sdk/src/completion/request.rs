//! What a completer is asked, and what it answers.

use std::collections::HashMap;

use crate::{middleware::RequestError, protocol};

/// The most values one response may hold, which the protocol caps.
const MAX_VALUES: usize = protocol::CompletionInfo::MAX_VALUES;

/// A request to complete one argument of a prompt or one variable of a
/// resource template.
#[derive(Clone, Debug)]
#[non_exhaustive]
pub struct CompletionRequest {
    /// What is being completed, as the client sent it: a prompt, by name,
    /// or a resource template, by its URI template or by a URI it serves.
    pub reference: protocol::Reference,
    /// The name of the argument or variable.
    pub argument: String,
    /// What the user has typed so far.
    pub value: String,
    /// The values of the other arguments that are already chosen.  Empty
    /// when the client sent none.
    pub arguments: HashMap<String, String>,
}

impl CompletionRequest {
    /// A request to complete `argument` of what `reference` names, with
    /// `value` typed so far and no other arguments chosen, for calling a
    /// completer in a unit test.  Set [`arguments`](Self::arguments) for
    /// the values already chosen.
    pub fn new(
        reference: protocol::Reference,
        argument: impl Into<String>,
        value: impl Into<String>,
    ) -> Self {
        Self {
            reference,
            argument: argument.into(),
            value: value.into(),
            arguments: HashMap::new(),
        }
    }
}

/// The candidates for one argument.  A response holds at most 100 values.
/// When a completer returns more, the server keeps the first 100, sets
/// `total` to the number returned unless the completer set it, and sets
/// `has_more`.  A completer that fetched only part of a larger set sets
/// `total` and `has_more` itself.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Completion {
    values: Vec<String>,
    total: Option<u32>,
    has_more: Option<bool>,
}

impl Completion {
    /// A completion with these candidate values.
    pub fn new<S: Into<String>>(values: impl IntoIterator<Item = S>) -> Self {
        Self {
            values: values.into_iter().map(Into::into).collect(),
            ..Self::default()
        }
    }

    /// The number of values that match in all, when the completer returns
    /// only some of them.
    #[must_use]
    pub fn total(mut self, total: u32) -> Self {
        self.total = Some(total);
        self
    }

    /// Whether more values than the ones returned match.
    #[must_use]
    pub fn has_more(mut self, has_more: bool) -> Self {
        self.has_more = Some(has_more);
        self
    }

    /// The wire form, cut to the protocol's limit.
    pub(crate) fn into_protocol(self) -> protocol::CompletionInfo {
        let mut info = protocol::CompletionInfo::default();
        info.total = self.total;
        info.has_more = self.has_more;
        info.values = self.values;
        if info.values.len() > MAX_VALUES {
            let count = u32::try_from(info.values.len()).unwrap_or(u32::MAX);
            info.total = info.total.or(Some(count));
            info.values.truncate(MAX_VALUES);
            info.has_more = Some(true);
        }
        info
    }
}

/// What a completer may return: a list of strings, a [`Completion`], or
/// either of those in a `Result`, whose error the client receives as any
/// handler's error is: a [`ProtocolError`](crate::ProtocolError) as it is,
/// and any other error with its text masked when the server masks error
/// details.
pub trait IntoCompletion {
    /// The completion, or the error that ends the request.
    ///
    /// # Errors
    ///
    /// Returns the error a `Result` holds.
    fn into_completion(self) -> Result<Completion, RequestError>;
}

impl IntoCompletion for Completion {
    fn into_completion(self) -> Result<Completion, RequestError> {
        Ok(self)
    }
}

impl<S: Into<String>> IntoCompletion for Vec<S> {
    fn into_completion(self) -> Result<Completion, RequestError> {
        Ok(Completion::new(self))
    }
}

impl<R: IntoCompletion, E: Into<RequestError>> IntoCompletion for Result<R, E> {
    fn into_completion(self) -> Result<Completion, RequestError> {
        self.map_err(Into::into)?.into_completion()
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::{Value, json};

    use super::{Completion, CompletionRequest};
    use crate::protocol::Reference;

    fn values(count: usize) -> Vec<String> {
        (0..count).map(|n| n.to_string()).collect()
    }

    fn wire(completion: &Completion) -> Value {
        let info = completion.clone().into_protocol();
        json!({
            "count": info.values.len(),
            "total": info.total,
            "hasMore": info.has_more,
        })
    }

    #[rstest]
    #[case::none(Completion::new(Vec::<String>::new()), json!({ "count": 0, "total": null, "hasMore": null }))]
    #[case::the_limit(Completion::new(values(100)), json!({ "count": 100, "total": null, "hasMore": null }))]
    #[case::one_over(Completion::new(values(101)), json!({ "count": 100, "total": 101, "hasMore": true }))]
    #[case::own_total_kept(Completion::new(values(150)).total(900), json!({ "count": 100, "total": 900, "hasMore": true }))]
    #[case::own_hints_passed(Completion::new(values(3)).total(9).has_more(true), json!({ "count": 3, "total": 9, "hasMore": true }))]
    fn a_completion_is_cut_to_the_limit(#[case] completion: Completion, #[case] expected: Value) {
        assert_eq!(wire(&completion), expected);
    }

    #[test]
    fn a_request_can_be_built_to_call_a_completer() {
        let request = CompletionRequest::new(Reference::for_prompt("p"), "arg", "va");

        assert_eq!(
            (request.argument, request.value, request.arguments.len()),
            ("arg".to_owned(), "va".to_owned(), 0)
        );
    }
}
