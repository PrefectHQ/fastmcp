//! Rename fixtures for exercising the list and lookup paths.

mod access;
mod completion;
#[cfg(feature = "http-server")]
mod headers;
pub(super) mod lookup;
mod provider;
mod versions;

use super::{
    Next, PromptKind, ResourceKind, ServedPrompt, ServedResource, ServedTool, ToolKind, Transform,
};
use crate::{Context, middleware::RequestError, protocol::JsonObject, tools::Tool};
use serde_json::json;
use std::borrow::Cow;

/// Renames the tool, prompt, and resource `from` to `to`, and gives every
/// tool `tags`.
#[derive(Clone)]
struct Rename {
    from: &'static str,
    to: &'static str,
    tags: Vec<&'static str>,
}

fn rename(from: &'static str, to: &'static str) -> Rename {
    Rename {
        from,
        to,
        tags: Vec::new(),
    }
}

impl Rename {
    #[cfg(feature = "http-server")]
    fn tagged(mut self, tags: &[&'static str]) -> Self {
        self.tags = tags.to_vec();
        self
    }

    fn outward(&self, name: &str) -> String {
        if name == self.from { self.to } else { name }.to_owned()
    }

    /// The name below for `name`, or `None` for the old name, which the
    /// rename hides.
    fn inward<'a>(&self, name: &'a str) -> Option<&'a str> {
        match name {
            name if name == self.to => Some(self.from),
            name if name == self.from => None,
            name => Some(name),
        }
    }

    fn tool(&self, mut tool: ServedTool) -> ServedTool {
        let name = self.outward(&tool.definition().name);
        let definition = tool.definition_mut();
        definition.name = Cow::Owned(name);
        if !self.tags.is_empty() {
            let meta = json!({"fastmcp": {"tags": self.tags}});
            definition.meta = Some(serde_json::from_value(meta).unwrap());
        }
        tool
    }
}

impl Transform for Rename {
    fn list_tools(
        &self,
        tools: Vec<ServedTool>,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<ServedTool>, RequestError>> + Send {
        std::future::ready(Ok(tools.into_iter().map(|tool| self.tool(tool)).collect()))
    }

    async fn get_tool(
        &self,
        name: &str,
        ctx: &Context,
        next: Next<'_, ToolKind>,
    ) -> Result<Option<ServedTool>, RequestError> {
        let Some(inner) = self.inward(name) else {
            return Ok(None);
        };
        Ok(next.get(inner, ctx).await?.map(|tool| self.tool(tool)))
    }

    fn list_prompts(
        &self,
        prompts: Vec<ServedPrompt>,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<ServedPrompt>, RequestError>> + Send {
        let renamed = prompts.into_iter().map(|mut prompt| {
            prompt.definition_mut().name = self.outward(&prompt.definition().name);
            prompt
        });
        std::future::ready(Ok(renamed.collect()))
    }

    async fn get_prompt(
        &self,
        name: &str,
        ctx: &Context,
        next: Next<'_, PromptKind>,
    ) -> Result<Option<ServedPrompt>, RequestError> {
        let Some(inner) = self.inward(name) else {
            return Ok(None);
        };
        let found = next.get(inner, ctx).await?;
        Ok(found.map(|prompt| {
            let name = self.outward(&prompt.definition().name);
            let mut definition = prompt.definition().clone();
            definition.name = name;
            prompt.with_definition(definition)
        }))
    }

    fn list_resources(
        &self,
        resources: Vec<ServedResource>,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<ServedResource>, RequestError>> + Send {
        let renamed = resources.into_iter().map(|mut resource| {
            resource.definition_mut().uri = self.outward(&resource.definition().uri);
            resource
        });
        std::future::ready(Ok(renamed.collect()))
    }

    async fn get_resource(
        &self,
        uri: &str,
        ctx: &Context,
        next: Next<'_, ResourceKind>,
    ) -> Result<Option<ServedResource>, RequestError> {
        let Some(inner) = self.inward(uri) else {
            return Ok(None);
        };
        let found = next.get(inner, ctx).await?;
        Ok(found.map(|mut resource| {
            resource.definition_mut().uri = self.outward(&resource.definition().uri);
            resource
        }))
    }
}

pub(super) fn echo(name: &str) -> Tool {
    let reply = name.to_owned();
    Tool::new(name, move |_: Context, _: JsonObject| {
        let reply = reply.clone();
        async move { reply }
    })
}
