//! [`Namespace`] as a transform, Python `FastMCP`'s `Namespace`: a server
//! that adds one prefixes every name and URI it serves.

use std::borrow::Cow;

use super::{
    Next, PromptKind, ResourceKind, ServedPrompt, ServedResource, ServedTemplate, ServedTool,
    TemplateKind, ToolKind, Transform,
};
use crate::{
    Context,
    middleware::RequestError,
    protocol::{CallToolResponse, GetPromptResponse, ReadResourceResponse},
    providers::{Namespace, namespace::rename_contents},
};

impl Namespace {
    /// `tool` named in the namespace, with the resource links its results
    /// carry rewritten into it.
    fn tool(&self, mut tool: ServedTool, name: String) -> ServedTool {
        tool.definition_mut().name = Cow::Owned(name);
        let namespace = self.clone();
        tool.wrap(move |params, ctx, inner| {
            let namespace = namespace.clone();
            async move {
                match inner.call(params, ctx).await? {
                    CallToolResponse::Complete(mut result) => {
                        namespace.links_in(&mut result.content);
                        Ok(CallToolResponse::Complete(result))
                    }
                    other => Ok(other),
                }
            }
        })
    }

    /// `prompt` named in the namespace, with the resource links its
    /// messages carry rewritten into it.
    fn prompt(&self, mut prompt: ServedPrompt, name: String) -> ServedPrompt {
        prompt.definition_mut().name = name;
        let namespace = self.clone();
        prompt.wrap(move |params, ctx, inner| {
            let namespace = namespace.clone();
            async move {
                match inner.call(params, ctx).await? {
                    GetPromptResponse::Complete(mut result) => {
                        for message in &mut result.messages {
                            namespace.links_in(std::slice::from_mut(&mut message.content));
                        }
                        Ok(GetPromptResponse::Complete(result))
                    }
                    other => Ok(other),
                }
            }
        })
    }
}

/// `read` with the URI of contents read at a URI below the namespace given
/// back as the URI the client read.
fn read_in<
    K: super::Kind<
            Params = crate::protocol::ReadResourceRequestParams,
            Response = ReadResourceResponse,
        >,
>(
    namespace: &Namespace,
    read: super::Served<K>,
) -> super::Served<K> {
    let namespace = namespace.clone();
    read.wrap(move |params, ctx, inner| {
        let outer = params.uri.clone();
        let below = namespace.inner_uri(&outer);
        async move {
            match inner.call(params, ctx).await? {
                ReadResourceResponse::Complete(mut result) => {
                    for contents in &mut result.contents {
                        rename_contents(contents, below.as_deref().unwrap_or(&outer), &outer);
                    }
                    Ok(ReadResourceResponse::Complete(result))
                }
                other => Ok(other),
            }
        }
    })
}

impl Transform for Namespace {
    fn project_version(&self, candidate: &mut super::VersionCandidate) {
        candidate
            .0
            .mounted(Some(self), &std::collections::HashMap::new());
    }

    fn list_tools(
        &self,
        tools: Vec<ServedTool>,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<ServedTool>, RequestError>> + Send {
        let named = tools.into_iter().map(|tool| {
            let name = self.name(&tool.definition().name);
            self.tool(tool, name)
        });
        std::future::ready(Ok(named.collect()))
    }

    async fn get_tool(
        &self,
        name: &str,
        ctx: &Context,
        next: Next<'_, ToolKind>,
    ) -> Result<Option<ServedTool>, RequestError> {
        let Some(inner) = self.inner_name(name) else {
            return Ok(None);
        };
        let found = next.get(inner, ctx).await?;
        Ok(found.map(|tool| self.tool(tool, name.to_owned())))
    }

    fn list_resources(
        &self,
        resources: Vec<ServedResource>,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<ServedResource>, RequestError>> + Send {
        let moved = resources.into_iter().map(|mut resource| {
            resource.definition_mut().uri = self.uri(&resource.definition().uri);
            read_in(self, resource)
        });
        std::future::ready(Ok(moved.collect()))
    }

    async fn get_resource(
        &self,
        uri: &str,
        ctx: &Context,
        next: Next<'_, ResourceKind>,
    ) -> Result<Option<ServedResource>, RequestError> {
        let Some(inner) = self.inner_uri(uri) else {
            return Ok(None);
        };
        let found = next.get(&inner, ctx).await?;
        Ok(found.map(|mut resource| {
            uri.clone_into(&mut resource.definition_mut().uri);
            read_in(self, resource)
        }))
    }

    fn list_resource_templates(
        &self,
        templates: Vec<ServedTemplate>,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<ServedTemplate>, RequestError>> + Send {
        let moved = templates.into_iter().map(|mut template| {
            let uri = self.uri(&template.definition().uri_template);
            template.definition_mut().uri_template = uri;
            read_in(self, template)
        });
        std::future::ready(Ok(moved.collect()))
    }

    async fn get_resource_template(
        &self,
        uri: &str,
        ctx: &Context,
        next: Next<'_, TemplateKind>,
    ) -> Result<Option<ServedTemplate>, RequestError> {
        let Some(inner) = self.inner_uri(uri) else {
            return Ok(None);
        };
        let found = next.get(&inner, ctx).await?;
        Ok(found.map(|mut template| {
            let moved = self.uri(&template.definition().uri_template);
            template.definition_mut().uri_template = moved;
            read_in(self, template)
        }))
    }

    fn list_prompts(
        &self,
        prompts: Vec<ServedPrompt>,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<ServedPrompt>, RequestError>> + Send {
        let named = prompts.into_iter().map(|prompt| {
            let name = self.name(&prompt.definition().name);
            self.prompt(prompt, name)
        });
        std::future::ready(Ok(named.collect()))
    }

    async fn get_prompt(
        &self,
        name: &str,
        ctx: &Context,
        next: Next<'_, PromptKind>,
    ) -> Result<Option<ServedPrompt>, RequestError> {
        let Some(inner) = self.inner_name(name) else {
            return Ok(None);
        };
        let found = next.get(inner, ctx).await?;
        Ok(found.map(|prompt| self.prompt(prompt, name.to_owned())))
    }
}
