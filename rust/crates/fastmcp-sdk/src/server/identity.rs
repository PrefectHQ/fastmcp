//! The server's name and version in each result's `_meta`.
//!
//! The 2026-07-28 revision has no `initialize` handshake to carry
//! `serverInfo`, so a server SHOULD put it under
//! `io.modelcontextprotocol/serverInfo` in the `_meta` of every result.

use rmcp::model::{
    CallToolResponse, CompleteResult, CustomResult, DiscoverResult, GetPromptResponse,
    GetSkillResult, Implementation, ListPromptsResult, ListResourceTemplatesResult,
    ListResourcesResult, ListSkillsResult, ListToolsResult, MetaObject, ReadResourceResponse,
};
use serde_json::{Value, to_value};

/// The `_meta` key that holds the server's identity.
const SERVER_INFO_KEY: &str = "io.modelcontextprotocol/serverInfo";

/// A result that the server can write its identity into.
pub(crate) trait Identified {
    /// Adds `server` under `io.modelcontextprotocol/serverInfo` in the
    /// result's `_meta`, keeping any other `_meta` entries.  A kind of
    /// result that has no `_meta` is left as it is.
    #[must_use]
    fn identify(self, server: &Implementation) -> Self;
}

fn insert(meta: &mut Option<MetaObject>, server: &Implementation) {
    let value = to_value(server).unwrap_or_default();
    meta.get_or_insert_default()
        .insert(SERVER_INFO_KEY.to_owned(), value);
}

/// Implements [`Identified`] for results whose `_meta` is the `meta` field.
macro_rules! with_meta_field {
    ($($result:ty),*) => {$(
        impl Identified for $result {
            fn identify(mut self, server: &Implementation) -> Self {
                insert(&mut self.meta, server);
                self
            }
        }
    )*};
}

with_meta_field!(
    CompleteResult,
    DiscoverResult,
    GetSkillResult,
    ListPromptsResult,
    ListResourceTemplatesResult,
    ListResourcesResult,
    ListSkillsResult,
    ListToolsResult
);

/// Implements [`Identified`] for a response that is either a complete
/// result or an input-required one.  rmcp marks its responses
/// non-exhaustive, so the match needs an arm for kinds fastmcp never sends,
/// which has no `_meta` here.
macro_rules! with_meta_in_variants {
    ($($response:ty),*) => {$(
        impl Identified for $response {
            fn identify(mut self, server: &Implementation) -> Self {
                match &mut self {
                    Self::Complete(result) => insert(&mut result.meta, server),
                    Self::InputRequired(result) => insert(&mut result.meta, server),
                    _ => {}
                }
                self
            }
        }
    )*};
}

with_meta_in_variants!(CallToolResponse, GetPromptResponse, ReadResourceResponse);

/// An extension's result is JSON, so its identity goes in the `_meta` of
/// the result when it is an object.  A `_meta` that is not an object is
/// replaced, since the protocol allows only an object there.
impl Identified for CustomResult {
    fn identify(mut self, server: &Implementation) -> Self {
        if let Value::Object(result) = &mut self.0 {
            let meta = result.remove("_meta").map(serde_json::from_value);
            let mut meta: Option<MetaObject> = meta.and_then(Result::ok);
            insert(&mut meta, server);
            result.insert("_meta".to_owned(), to_value(meta).unwrap_or_default());
        }
        self
    }
}

#[cfg(test)]
mod tests {
    use rmcp::model::{GetPromptRequestParams, ReadResourceRequestParams};
    use schemars::JsonSchema;
    use serde::Deserialize;
    use serde_json::{Value, json};

    use rmcp::model::{CallToolResponse, CreateTaskResult, Task, TaskStatus};

    use super::Identified;
    use crate::{
        Context, FastMCP,
        client::Client,
        prompts::{Arguments, Message, Prompt},
        protocol::{CallToolResult, GetSkillRequestParams, Implementation},
        resources::{Params, Resource},
        skills::Skill,
        tools::Tool,
    };

    #[derive(Deserialize, JsonSchema)]
    struct Empty {}

    fn server() -> FastMCP {
        let skill = Skill::new("review", "Review a change.", "Read the diff.\n").unwrap();
        let template = Resource::new("r://{id}", |_: Context, _: Params| async { "t" }).unwrap();
        let prompt = Prompt::new("p", |_: Context, _: Arguments| async {
            vec![Message::user("p")]
        });
        FastMCP::new("identified")
            .version("1.2.3")
            .tool(Tool::new("t", |_: Context, _: Empty| async { "t" }))
            .resource(template)
            .prompt(prompt)
            .skill(skill)
    }

    fn identity() -> Value {
        json!({ "io.modelcontextprotocol/serverInfo": { "name": "identified", "version": "1.2.3" } })
    }

    #[tokio::test]
    async fn every_list_result_names_the_server() {
        let client = Client::connect(&server()).await.unwrap();
        let peer = client.connection().service();

        let metas = [
            json!(peer.list_tools(None).await.unwrap().meta),
            json!(peer.list_resources(None).await.unwrap().meta),
            json!(peer.list_resource_templates(None).await.unwrap().meta),
            json!(peer.list_prompts(None).await.unwrap().meta),
            json!(peer.list_skills(None).await.unwrap().meta),
        ];

        assert_eq!(metas, std::array::from_fn(|_| identity()));
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn every_completed_call_names_the_server() {
        let client = Client::connect(&server()).await.unwrap();
        let peer = client.connection().service();
        let skill = GetSkillRequestParams::new("skill://review/SKILL.md");

        let metas = [
            json!(client.call_tool_raw("t", json!({})).await.unwrap().meta),
            json!(
                peer.read_resource(ReadResourceRequestParams::new("r://1"))
                    .await
                    .unwrap()
                    .meta
            ),
            json!(
                peer.get_prompt(GetPromptRequestParams::new("p"))
                    .await
                    .unwrap()
                    .meta
            ),
            json!(peer.get_skill(skill).await.unwrap().meta),
        ];

        let mut tool_meta = identity();
        tool_meta["fastmcp"] = json!({ "wrap_result": true });
        assert_eq!(metas, [tool_meta, identity(), identity(), identity()]);
        client.close().await.unwrap();
    }

    #[test]
    fn a_result_without_a_meta_is_left_as_it_is() {
        let task = Task::new("1", TaskStatus::Working, "now", "now");
        let response = CallToolResponse::Task(CreateTaskResult::new(task));
        let server = Implementation::new("identified", "1.2.3");

        let identified = response.identify(&server);

        assert!(matches!(identified, CallToolResponse::Task(t) if t.meta.is_none()));
    }

    #[test]
    fn identifying_keeps_the_meta_entries_that_are_already_there() {
        let mut result = CallToolResult::success(vec![]);
        result.meta = Some(json!({ "mine": 1 }).as_object().cloned().unwrap().into());
        let server = Implementation::new("identified", "1.2.3");

        let response = CallToolResponse::Complete(result);

        let identified = response.identify(&server);

        let keeps_and_adds = |result: &CallToolResult| {
            let meta = json!(&result.meta);
            meta["mine"] == 1 && meta["io.modelcontextprotocol/serverInfo"]["name"] == "identified"
        };
        assert!(matches!(identified, CallToolResponse::Complete(r) if keeps_and_adds(&r)));
    }
}
