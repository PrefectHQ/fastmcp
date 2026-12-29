//! Python's `tool_names` for a mount: tools served under new names.

use std::{borrow::Cow, collections::HashMap, sync::Arc};

use futures::future::OptionFuture;

use super::{DynProvider, Provider};
use crate::{
    Context,
    middleware::RequestError,
    protocol::{
        CallToolRequestParams, CallToolResponse, GetPromptRequestParams, GetPromptResponse, Prompt,
        ReadResourceRequestParams, ReadResourceResponse, Resource, ResourceTemplate, Tool,
    },
    tools::TaskConfig,
};

/// `provider` with each tool that `names` maps from served under its new
/// name, and not under its old one.  With no names it is `provider`.
pub(super) fn wrap(
    provider: Arc<dyn DynProvider>,
    names: HashMap<String, String>,
) -> Arc<dyn DynProvider> {
    if names.is_empty() {
        return provider;
    }
    let old = names
        .iter()
        .map(|(old, new)| (new.clone(), old.clone()))
        .collect();
    Arc::new(Renamed {
        inner: provider,
        new: names,
        old,
    })
}

/// A provider some of whose tools have new names.
struct Renamed {
    inner: Arc<dyn DynProvider>,
    /// Each renamed tool's new name, by its old one.
    new: HashMap<String, String>,
    /// Each renamed tool's old name, by its new one.
    old: HashMap<String, String>,
}

impl Renamed {
    /// The inner provider's name for the tool called `name` here, or `None`
    /// for an old name, which is not served.
    fn inner_name<'a>(&'a self, name: &'a str) -> Option<&'a str> {
        match self.old.get(name) {
            Some(old) => Some(old),
            None => (!self.new.contains_key(name)).then_some(name),
        }
    }

    /// `params` with the inner provider's name for the tool, or `None` for
    /// an old name.
    fn inner_call(&self, mut params: CallToolRequestParams) -> Option<CallToolRequestParams> {
        params.name = Cow::Owned(self.inner_name(&params.name)?.to_owned());
        Some(params)
    }

    /// `tool` under the name it has here.
    fn outer(&self, mut tool: Tool) -> Tool {
        if let Some(new) = self.new.get(&*tool.name) {
            tool.name = Cow::Owned(new.clone());
        }
        tool
    }
}

impl Provider for Renamed {
    async fn list_tools(&self, ctx: &Context) -> Result<Vec<Tool>, RequestError> {
        let tools = self.inner.list_tools(ctx).await?;
        crate::transforms::checks::rename(|key| {
            self.new.get(key).cloned().unwrap_or_else(|| key.to_owned())
        });
        Ok(tools.into_iter().map(|tool| self.outer(tool)).collect())
    }

    async fn get_tool(&self, name: &str, ctx: &Context) -> Result<Option<Tool>, RequestError> {
        let Some(inner) = self.inner_name(name) else {
            return Ok(None);
        };
        let tool = self.inner.get_tool(inner, ctx).await?;
        crate::transforms::checks::rename(|key| {
            self.new.get(key).cloned().unwrap_or_else(|| key.to_owned())
        });
        Ok(tool.map(|tool| self.outer(tool)))
    }

    async fn tool_task_config(&self, name: &str, ctx: &Context) -> Option<TaskConfig> {
        let inner = self.inner_name(name)?;
        self.inner.tool_task_config(inner, ctx).await
    }

    async fn call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
    ) -> Result<Option<CallToolResponse>, RequestError> {
        // Dispatch looks a tool up before it calls it, so only a caller that
        // skips the lookup calls an old name.
        let call = self
            .inner_call(params)
            .map(|params| self.inner.call_tool(params, ctx));
        Ok(OptionFuture::from(call).await.transpose()?.flatten())
    }

    async fn list_resources(&self, ctx: &Context) -> Result<Vec<Resource>, RequestError> {
        self.inner.list_resources(ctx).await
    }

    async fn list_resource_templates(
        &self,
        ctx: &Context,
    ) -> Result<Vec<ResourceTemplate>, RequestError> {
        self.inner.list_resource_templates(ctx).await
    }

    async fn get_resource(
        &self,
        uri: &str,
        ctx: &Context,
    ) -> Result<Option<Resource>, RequestError> {
        self.inner.get_resource(uri, ctx).await
    }

    async fn get_resource_template(
        &self,
        uri: &str,
        ctx: &Context,
    ) -> Result<Option<ResourceTemplate>, RequestError> {
        self.inner.get_resource_template(uri, ctx).await
    }

    fn read_resource(
        &self,
        params: ReadResourceRequestParams,
        ctx: Context,
    ) -> impl Future<Output = Result<Option<ReadResourceResponse>, RequestError>> + Send {
        self.inner.read_resource(params, ctx)
    }

    async fn list_prompts(&self, ctx: &Context) -> Result<Vec<Prompt>, RequestError> {
        self.inner.list_prompts(ctx).await
    }

    async fn get_prompt(&self, name: &str, ctx: &Context) -> Result<Option<Prompt>, RequestError> {
        self.inner.get_prompt(name, ctx).await
    }

    fn render_prompt(
        &self,
        params: GetPromptRequestParams,
        ctx: Context,
    ) -> impl Future<Output = Result<Option<GetPromptResponse>, RequestError>> + Send {
        self.inner.render_prompt(params, ctx)
    }

    fn start(&self) -> impl Future<Output = Result<(), crate::extension::StartError>> + Send {
        self.inner.start()
    }

    fn stop(&self) -> impl Future<Output = ()> + Send {
        self.inner.stop()
    }
}
