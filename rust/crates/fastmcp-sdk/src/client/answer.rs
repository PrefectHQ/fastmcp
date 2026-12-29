//! The client's answers to the server's input requests.

#![expect(
    deprecated,
    reason = "2026-07-28 deprecates sampling and roots, which fastmcp still offers"
)]

use futures::future::try_join_all;
use rmcp::{
    ErrorData,
    model::{
        CreateMessageRequestMethod, ElicitRequestParams, ElicitResult, ElicitationAction,
        InputRequest, InputRequests, InputResponses, ListRootsResult,
    },
};
use serde_json::Value;

use super::handlers::Handlers;

/// A response that does not serialize is a bug in this client.
fn unserializable(error: impl std::fmt::Display) -> ErrorData {
    ErrorData::internal_error(error.to_string(), None)
}

const UNANSWERABLE: &str = "the client cannot answer this kind of input request";

impl Handlers {
    /// Answers every request, concurrently, under the key the server gave
    /// it.  The first handler error ends the call.
    pub(crate) async fn answer(
        &self,
        requests: InputRequests,
    ) -> Result<InputResponses, ErrorData> {
        let answers = requests.into_iter().map(|(key, request)| async move {
            Ok::<_, ErrorData>((key, self.respond(request).await?))
        });
        Ok(try_join_all(answers).await?.into_iter().collect())
    }

    async fn respond(&self, request: InputRequest) -> Result<Value, ErrorData> {
        let answer = match request {
            InputRequest::CreateMessage(request) => {
                serde_json::to_value(self.sample(request.params).await?)
            }
            InputRequest::Elicitation(request) => {
                serde_json::to_value(self.elicit(request.params).await)
            }
            // The kind left is `roots/list`; a request kind a later protocol
            // adds is not one this client can answer.
            other => matches!(other, InputRequest::ListRoots(_))
                .then(|| serde_json::to_value(ListRootsResult::new(self.roots.current())))
                .ok_or(ErrorData::invalid_request(UNANSWERABLE, None))?,
        };
        answer.map_err(unserializable)
    }

    async fn sample(
        &self,
        params: rmcp::model::CreateMessageRequestParams,
    ) -> Result<rmcp::model::CreateMessageResult, ErrorData> {
        match &self.sampling {
            Some(sampling) => (sampling.handler)(params).await,
            None => Err(ErrorData::method_not_found::<CreateMessageRequestMethod>()),
        }
    }

    /// The handler for the mode the request asks in.  Without one, the
    /// client declines, as it declared no support for that mode.
    async fn elicit(&self, params: ElicitRequestParams) -> ElicitResult {
        let handler = match params {
            ElicitRequestParams::UrlElicitationParams { .. } => &self.url_elicitation,
            _ => &self.elicitation,
        };
        match handler {
            Some(handler) => handler(params).await,
            None => ElicitResult::new(ElicitationAction::Decline),
        }
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use schemars::JsonSchema;
    use serde::Deserialize;
    use serde_json::json;

    use crate::{
        Context, FastMCP, ProtocolError,
        client::{
            Client, ClientBuilder, ClientError,
            probe::{self, Probe, accepting, model_answer},
        },
        elicitation::InputRequired,
        protocol::{
            CreateMessageRequestParams, CreateMessageResult, ElicitRequest, ElicitRequestParams,
            ElicitResult, ElicitationAction, ElicitationSchema, InputRequest,
        },
        tools::{Tool, ToolError},
    };

    async fn model_failure(
        _: CreateMessageRequestParams,
    ) -> Result<CreateMessageResult, ProtocolError> {
        Err(ProtocolError::internal("the model is down"))
    }

    async fn probed(builder: ClientBuilder) -> Client {
        probe::connect(Probe::tools_only(), builder)
            .await
            .0
            .unwrap()
    }

    #[test]
    fn a_response_that_does_not_serialize_is_an_internal_error() {
        let cause = serde_json::from_str::<serde_json::Value>("{").unwrap_err();

        let error = super::unserializable(cause);

        assert_eq!(error.code, rmcp::model::ErrorCode::INTERNAL_ERROR);
    }

    #[tokio::test]
    async fn a_sampling_handler_answers_the_servers_request() {
        let client = probed(Client::builder().on_sampling(model_answer)).await;

        let answer = client.call_tool("sample", json!({})).await.unwrap();

        let answer = probe::json_of(&answer);
        assert_eq!(
            (&answer["model"], &answer["content"]["text"]),
            (&json!("stub-model"), &json!("a completion"))
        );
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn a_sampling_handler_that_fails_fails_the_call_with_its_error() {
        let client = probed(Client::builder().on_sampling(model_failure)).await;

        let error = client.call_tool("sample", json!({})).await.unwrap_err();

        assert!(
            matches!(&error, ClientError::Protocol(e) if e.to_string().contains("the model is down")),
            "{error:?}"
        );
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn a_request_for_sampling_without_a_handler_is_method_not_found() {
        let client = probed(Client::builder()).await;

        let error = client.call_tool("sample", json!({})).await.unwrap_err();

        assert!(
            matches!(&error, ClientError::Protocol(e) if e.code() == -32601),
            "{error:?}"
        );
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn an_elicitation_handler_answers_a_form_request() {
        let builder = Client::builder().on_elicitation(|_| async {
            ElicitResult::new(ElicitationAction::Accept).with_content(json!({ "name": "Ada" }))
        });
        let client = probed(builder).await;

        let answer = client.call_tool("ask", json!({})).await.unwrap();

        let answer = probe::json_of(&answer);
        assert_eq!(
            (&answer["action"], &answer["content"]["name"]),
            (&json!("accept"), &json!("Ada"))
        );
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn a_url_elicitation_handler_gets_the_url_to_open() {
        let (seen, mut asked) = tokio::sync::mpsc::unbounded_channel();
        let builder = Client::builder().on_url_elicitation(move |params| {
            drop(seen.send(params));
            std::future::ready(ElicitResult::new(ElicitationAction::Accept))
        });
        let client = probed(builder).await;

        let answer = client.call_tool("ask_url", json!({})).await.unwrap();

        assert_eq!(probe::json_of(&answer)["action"], "accept");
        assert!(
            matches!(
                asked.try_recv().unwrap(),
                ElicitRequestParams::UrlElicitationParams { url, elicitation_id, .. }
                    if url == "https://example.com/connect" && elicitation_id == "connect-1"
            ),
            "the handler got something other than the URL request"
        );
        client.close().await.unwrap();
    }

    #[rstest]
    #[case::a_form_request_with_only_a_url_handler(Client::builder().on_url_elicitation(accepting), "ask")]
    #[case::a_url_request_with_only_a_form_handler(Client::builder().on_elicitation(accepting), "ask_url")]
    #[case::a_url_request_with_no_handler(Client::builder(), "ask_url")]
    #[tokio::test]
    async fn a_request_in_a_mode_with_no_handler_is_declined(
        #[case] builder: ClientBuilder,
        #[case] tool: &str,
    ) {
        let client = probed(builder).await;

        let answer = client.call_tool(tool, json!({})).await.unwrap();

        assert_eq!(probe::json_of(&answer)["action"], "decline");
        client.close().await.unwrap();
    }

    #[derive(Deserialize, JsonSchema)]
    struct Nothing {}

    /// A fastmcp-sdk server with a tool that asks for `request`, and checks
    /// the client declared the mode it asks in.
    fn asking(request: ElicitRequestParams) -> FastMCP {
        let tool = Tool::new("ask", move |ctx: Context, _: Nothing| {
            let request = InputRequest::Elicitation(ElicitRequest::new(request.clone()));
            let answered = ctx
                .raw_input_responses()
                .is_some_and(|answers| answers.contains_key("input"));
            async move {
                if answered {
                    return Ok("answered");
                }
                let asked = InputRequired::new([("input".to_owned(), request)]);
                Err(ToolError::input_required(asked))
            }
        });
        FastMCP::new("asks").tool(tool)
    }

    fn form() -> ElicitRequestParams {
        ElicitRequestParams::FormElicitationParams {
            meta: None,
            message: "Name?".to_owned(),
            requested_schema: ElicitationSchema::builder().build().unwrap(),
        }
    }

    fn url() -> ElicitRequestParams {
        ElicitRequestParams::UrlElicitationParams {
            meta: None,
            message: "Sign in".to_owned(),
            url: "https://example.com/connect".to_owned(),
            elicitation_id: "connect-1".to_owned(),
        }
    }

    #[rstest]
    #[case::form_with_a_form_handler(form(), Client::builder().on_elicitation(accepting), None)]
    #[case::url_with_a_url_handler(url(), Client::builder().on_url_elicitation(accepting), None)]
    #[case::url_with_both_handlers(
        url(),
        Client::builder().on_elicitation(accepting).on_url_elicitation(accepting),
        None
    )]
    #[case::form_with_only_a_url_handler(
        form(),
        Client::builder().on_url_elicitation(accepting),
        Some("elicitation.form")
    )]
    #[case::url_with_only_a_form_handler(
        url(),
        Client::builder().on_elicitation(accepting),
        Some("elicitation.url")
    )]
    #[tokio::test]
    async fn the_server_checks_the_mode_the_client_declared(
        #[case] request: ElicitRequestParams,
        #[case] builder: ClientBuilder,
        #[case] missing: Option<&str>,
    ) {
        let client = builder.connect(&asking(request)).await.unwrap();

        let outcome = client.call_tool("ask", json!({})).await;

        let reported = outcome.map(|result| result.text().map(str::to_owned));
        let expected = missing.map_or_else(
            || Ok(Some("answered".to_owned())),
            |mode| Err(format!("the request needs the client's {mode} capability, which the client did not declare (-32021)")),
        );
        assert_eq!(reported.map_err(|error| error.to_string()), expected);
        client.close().await.unwrap();
    }
}
