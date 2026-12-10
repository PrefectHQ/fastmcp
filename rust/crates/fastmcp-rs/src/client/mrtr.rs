//! Calls that the server answers with input requests: the client answers
//! them with its handlers and calls again, until the server returns a
//! result.
//!
//! rmcp has a loop for this, which the client does not use, because the
//! client's `timeout` has to cover each trip to the server and not the time
//! a handler takes, and rmcp's loop gives the caller no way in between.

use std::time::Duration;

use futures::{FutureExt, future::BoxFuture};
use rmcp::{
    RoleClient,
    model::{
        CallToolRequestParams, CallToolResponse, CallToolResult, DEFAULT_MRTR_MAX_ROUNDS,
        GetPromptRequestParams, GetPromptResponse, GetPromptResult, InputRequiredResult,
        InputResponses, ReadResourceRequestParams, ReadResourceResponse, ReadResourceResult,
    },
    service::{Peer, ServiceError},
};

use super::{ClientError, Connection, service_error};

/// What the server answered one call with.
pub(crate) enum Round<T> {
    Done(T),
    Input(InputRequiredResult),
}

/// A request that can call again with the answers to the server's input
/// requests.
pub(crate) trait Retry: Clone + Send + 'static {
    type Result: Send + 'static;

    fn send(
        self,
        peer: Peer<RoleClient>,
    ) -> BoxFuture<'static, Result<Round<Self::Result>, ServiceError>>;

    fn retry(&mut self, responses: Option<InputResponses>, state: Option<String>);
}

/// `Retry` for a request whose `*_once` method on the peer returns
/// `$response`, which is the `Complete` result, an `InputRequired` one, or
/// something this client does not drive, such as a task.
macro_rules! retry {
    ($params:ty, $result:ty, $response:ident, $once:ident) => {
        impl Retry for $params {
            type Result = $result;

            fn send(
                self,
                peer: Peer<RoleClient>,
            ) -> BoxFuture<'static, Result<Round<$result>, ServiceError>> {
                async move {
                    match peer.$once(self).await? {
                        $response::Complete(result) => Ok(Round::Done(result)),
                        $response::InputRequired(input) => Ok(Round::Input(input)),
                        _ => Err(ServiceError::UnexpectedResponse),
                    }
                }
                .boxed()
            }

            fn retry(&mut self, responses: Option<InputResponses>, state: Option<String>) {
                self.input_responses = responses;
                self.request_state = state;
            }
        }
    };
}

retry!(
    CallToolRequestParams,
    CallToolResult,
    CallToolResponse,
    call_tool_once
);
retry!(
    GetPromptRequestParams,
    GetPromptResult,
    GetPromptResponse,
    get_prompt_once
);
retry!(
    ReadResourceRequestParams,
    ReadResourceResult,
    ReadResourceResponse,
    read_resource_once
);

/// How long to wait before calling again after a round that asked for
/// nothing but a new `requestState`, which a server does to shed load.
/// The wait doubles with each such round, up to four times the step.
const IDLE_STEP: Duration = if cfg!(test) {
    Duration::from_millis(1)
} else {
    Duration::from_millis(50)
};

impl Connection {
    /// Sends `params`, and answers each input-required result with the
    /// handlers until the server returns a result.  The client's timeout
    /// covers each send and not the handlers, which may wait for a person
    /// or a model.
    pub(crate) async fn drive<P: Retry>(&self, mut params: P) -> Result<P::Result, ClientError> {
        let peer = self.service().peer();
        let mut idle = 0_u32;
        for _ in 0..DEFAULT_MRTR_MAX_ROUNDS {
            let input = match self.request(params.clone().send(peer.clone())).await? {
                Round::Done(result) => return Ok(result),
                Round::Input(input) => input,
            };
            let requests = input.input_requests.unwrap_or_default();
            if requests.is_empty() {
                tokio::time::sleep(IDLE_STEP * (1 << idle.min(2))).await;
                idle += 1;
            } else {
                idle = 0;
            }
            let responses = self
                .handlers
                .answer(requests)
                .await
                .map_err(|error| ClientError::Protocol(error.into()))?;
            params.retry(
                (!responses.is_empty()).then_some(responses),
                input.request_state,
            );
        }
        let rounds = ServiceError::InputRequiredRoundsExceeded {
            max_rounds: DEFAULT_MRTR_MAX_ROUNDS,
        };
        Err(service_error(rounds))
    }
}

#[cfg(test)]
mod tests {
    use std::time::Duration;

    use rstest::rstest;
    use serde_json::json;

    use crate::{
        ProtocolError,
        client::{
            Client, ClientBuilder, ClientError, ClientExtension,
            probe::{self, Probe},
        },
        protocol::{ElicitResult, ElicitationAction},
    };

    /// An extension that declares support for tasks, which a server needs
    /// to know before it answers a call with one.
    struct Tasks;

    impl ClientExtension for Tasks {
        fn identifier(&self) -> &'static str {
            "io.modelcontextprotocol/tasks"
        }
    }

    async fn probed(builder: ClientBuilder) -> Client {
        probe::connect(Probe::tools_only(), builder)
            .await
            .0
            .unwrap()
    }

    /// An elicitation handler that takes `think` to answer.
    fn thinking(builder: ClientBuilder, think: Duration) -> ClientBuilder {
        builder.on_elicitation(move |_| async move {
            tokio::time::sleep(think).await;
            ElicitResult::new(ElicitationAction::Accept)
        })
    }

    #[tokio::test]
    async fn the_timeout_does_not_count_the_time_a_handler_takes() {
        let builder = thinking(
            Client::builder().timeout(Duration::from_millis(50)),
            Duration::from_millis(300),
        );
        let client = probed(builder).await;

        let answer = client.call_tool("ask", json!({})).await.unwrap();

        assert_eq!(probe::json_of(&answer)["action"], "accept");
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn a_request_state_comes_back_on_the_next_call() {
        let client = probed(Client::builder()).await;

        let answer = client.call_tool("stateful", json!({})).await.unwrap();

        assert_eq!(answer.text(), Some("done:s1"));
        client.close().await.unwrap();
    }

    #[rstest]
    #[case::endless_rounds("endless", "did not complete within 10")]
    #[case::input_required_with_nothing_asked("empty", "unexpected response")]
    #[case::a_task("task", "unexpected response")]
    #[tokio::test]
    async fn a_result_the_client_cannot_follow_is_an_error(
        #[case] tool: &str,
        #[case] expected: &str,
    ) {
        let client = probed(Client::builder().extension(Tasks)).await;

        let error = client.call_tool(tool, json!({})).await.unwrap_err();

        assert!(
            error
                .to_string()
                .to_lowercase()
                .contains(&expected.to_lowercase()),
            "{error}"
        );
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn a_prompt_with_input_requests_is_answered_like_a_tool_call() {
        let client = probed(Client::builder().roots([])).await;

        let prompt = client.get_prompt("p", json!({})).await.unwrap();

        assert_eq!(prompt.description.as_deref(), Some(r#"{"roots":[]}"#));
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn a_resource_with_input_requests_is_answered_like_a_tool_call() {
        let client = probed(Client::builder().roots([])).await;

        let resource = client.read_resource("file:///r").await.unwrap();

        let text = json!(resource.contents[0])["text"].clone();
        assert_eq!(text, json!(r#"{"roots":[]}"#));
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn a_handler_error_fails_the_call() {
        let builder =
            Client::builder().on_sampling(|_| async { Err(ProtocolError::internal("down")) });
        let client = probed(builder).await;

        let error = client.call_tool("sample", json!({})).await.unwrap_err();

        assert!(matches!(error, ClientError::Protocol(_)), "{error:?}");
        client.close().await.unwrap();
    }
}
