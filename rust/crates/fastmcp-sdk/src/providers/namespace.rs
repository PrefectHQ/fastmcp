//! [`Namespace`]: the prefix on a provider's names and URIs.

use std::{borrow::Cow, sync::Arc};

use futures::future::OptionFuture;

use super::{DynProvider, Provider};
use crate::{
    Context,
    middleware::RequestError,
    protocol::{
        CallToolRequestParams, CallToolResponse, ContentBlock, GetPromptRequestParams,
        GetPromptResponse, Prompt, ReadResourceRequestParams, ReadResourceResponse, Resource,
        ResourceContents, ResourceTemplate, Tool,
    },
    tools::TaskConfig,
};

/// A prefix on the names and URIs of a provider's components, so that two
/// providers, or two mounted servers, can serve components of the same name
/// side by side.  It is Python `FastMCP`'s `Namespace` transform:
///
/// - a tool or prompt named `add` is `math_add` in `Namespace::new("math")`;
/// - a resource or template at `data://info` is at `data://math/info`;
/// - a URI without `://`, such as `urn:example:config`, stays as it is.
///
/// Resource links in tool results and prompt messages are rewritten into
/// the namespace too, so a client can read what they point at, and so is
/// the URI of the contents a read returns when it is the URI the client
/// read.
///
/// ```
/// use fastmcp::providers::Namespace;
///
/// let math = Namespace::new("math");
/// assert_eq!(math.name("add"), "math_add");
/// assert_eq!(math.uri("data://info"), "data://math/info");
/// assert_eq!(math.uri("urn:example:config"), "urn:example:config");
/// ```
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Namespace(String);

impl Namespace {
    /// The namespace `prefix`.
    pub fn new(prefix: impl Into<String>) -> Self {
        Self(prefix.into())
    }

    /// `name` in the namespace, as a tool or prompt is listed.
    pub fn name(&self, name: &str) -> String {
        format!("{}_{name}", self.0)
    }

    /// `uri` in the namespace, as a resource or template is listed:
    /// the prefix and a `/` after the scheme's `://`.
    pub fn uri(&self, uri: &str) -> String {
        match uri.split_once("://") {
            Some((scheme, rest)) if !scheme.is_empty() && !scheme.contains(':') => {
                format!("{scheme}://{}/{rest}", self.0)
            }
            _ => uri.to_owned(),
        }
    }

    /// The name a namespaced `name` had, or `None` when it is not in the
    /// namespace.
    pub(crate) fn inner_name<'a>(&self, name: &'a str) -> Option<&'a str> {
        name.strip_prefix(&self.0)?.strip_prefix('_')
    }

    /// The URI a namespaced `uri` had, or `None` when it is not in the
    /// namespace.  A URI without `://` was not changed, so it is its own.
    pub(crate) fn inner_uri(&self, uri: &str) -> Option<String> {
        if self.uri(uri) == uri {
            return Some(uri.to_owned());
        }
        let (scheme, rest) = uri.split_once("://")?;
        let rest = rest.strip_prefix(&self.0)?.strip_prefix('/')?;
        Some(format!("{scheme}://{rest}"))
    }

    /// Rewrites the URI of each resource link in `content` into the
    /// namespace.
    pub(crate) fn links_in(&self, content: &mut [ContentBlock]) {
        for block in content {
            if let ContentBlock::ResourceLink(link) = block {
                link.uri = self.uri(&link.uri);
            }
        }
    }
}

/// `provider` with its components in `namespace`, or as it is without one.
/// An empty namespace is none, as in Python, so `Some("")` names nothing
/// `_tool` or `data:///rest`.
pub(super) fn wrap(
    provider: Arc<dyn DynProvider>,
    namespace: Option<&str>,
) -> Arc<dyn DynProvider> {
    match namespace.filter(|namespace| !namespace.is_empty()) {
        Some(namespace) => Arc::new(Namespaced {
            inner: provider,
            namespace: Namespace::new(namespace),
        }),
        None => provider,
    }
}

/// A provider whose components are in a namespace.
struct Namespaced {
    inner: Arc<dyn DynProvider>,
    namespace: Namespace,
}

impl Namespaced {
    /// `params` with the tool's name inside the namespace, or `None` for a
    /// name outside it.
    fn inner_call(&self, mut params: CallToolRequestParams) -> Option<CallToolRequestParams> {
        params.name = Cow::Owned(self.namespace.inner_name(&params.name)?.to_owned());
        Some(params)
    }
}

impl Provider for Namespaced {
    async fn list_tools(&self, ctx: &Context) -> Result<Vec<Tool>, RequestError> {
        let mut tools = self.inner.list_tools(ctx).await?;
        crate::transforms::checks::rename(|key| self.namespace.name(key));
        for tool in &mut tools {
            tool.name = Cow::Owned(self.namespace.name(&tool.name));
        }
        Ok(tools)
    }

    async fn get_tool(&self, name: &str, ctx: &Context) -> Result<Option<Tool>, RequestError> {
        let Some(inner) = self.namespace.inner_name(name) else {
            return Ok(None);
        };
        let tool = self.inner.get_tool(inner, ctx).await?;
        crate::transforms::checks::rename(|key| self.namespace.name(key));
        Ok(tool.map(|mut tool| {
            tool.name = Cow::Owned(name.to_owned());
            tool
        }))
    }

    async fn tool_task_config(&self, name: &str, ctx: &Context) -> Option<TaskConfig> {
        let inner = self.namespace.inner_name(name)?;
        self.inner.tool_task_config(inner, ctx).await
    }

    async fn call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
    ) -> Result<Option<CallToolResponse>, RequestError> {
        // Dispatch looks a tool up before it calls it, so only a caller that
        // skips the lookup calls a name outside the namespace.
        let call = self
            .inner_call(params)
            .map(|params| self.inner.call_tool(params, ctx));
        let response = OptionFuture::from(call).await.transpose()?.flatten();
        Ok(response.map(|response| match response {
            CallToolResponse::Complete(mut result) => {
                self.namespace.links_in(&mut result.content);
                CallToolResponse::Complete(result)
            }
            other => other,
        }))
    }

    async fn list_resources(&self, ctx: &Context) -> Result<Vec<Resource>, RequestError> {
        let mut resources = self.inner.list_resources(ctx).await?;
        crate::transforms::checks::rename(|key| self.namespace.uri(key));
        for resource in &mut resources {
            resource.uri = self.namespace.uri(&resource.uri);
        }
        Ok(resources)
    }

    async fn list_resource_templates(
        &self,
        ctx: &Context,
    ) -> Result<Vec<ResourceTemplate>, RequestError> {
        let mut templates = self.inner.list_resource_templates(ctx).await?;
        crate::transforms::checks::rename(|key| self.namespace.uri(key));
        for template in &mut templates {
            template.uri_template = self.namespace.uri(&template.uri_template);
        }
        Ok(templates)
    }

    async fn get_resource(
        &self,
        uri: &str,
        ctx: &Context,
    ) -> Result<Option<Resource>, RequestError> {
        let inner = self.namespace.inner_uri(uri);
        let found = inner
            .as_deref()
            .map(|inner| self.inner.get_resource(inner, ctx));
        let found = OptionFuture::from(found).await.transpose()?.flatten();
        crate::transforms::checks::rename(|key| self.namespace.uri(key));
        Ok(found.map(|mut resource| {
            uri.clone_into(&mut resource.uri);
            resource
        }))
    }

    async fn get_resource_template(
        &self,
        uri: &str,
        ctx: &Context,
    ) -> Result<Option<ResourceTemplate>, RequestError> {
        let inner = self.namespace.inner_uri(uri);
        let found = (inner.as_deref()).map(|inner| self.inner.get_resource_template(inner, ctx));
        let found = OptionFuture::from(found).await.transpose()?.flatten();
        crate::transforms::checks::rename(|key| self.namespace.uri(key));
        Ok(found.map(|mut template| {
            template.uri_template = self.namespace.uri(&template.uri_template);
            template
        }))
    }

    async fn read_resource(
        &self,
        params: ReadResourceRequestParams,
        mut ctx: Context,
    ) -> Result<Option<ReadResourceResponse>, RequestError> {
        // Dispatch looks a URI up before it reads it, so only a caller that
        // skips the lookup reads a URI outside the namespace.
        let outer = params.uri.clone();
        let inner = self.namespace.inner_uri(&params.uri);
        ctx.provider_template = ctx
            .provider_template
            .as_deref()
            .and_then(|template| self.namespace.inner_uri(template));
        let read = inner.clone().map(|inner| {
            let mut params = params;
            params.uri = inner;
            self.inner.read_resource(params, ctx)
        });
        let response = OptionFuture::from(read).await.transpose()?.flatten();
        let inner = inner.unwrap_or_default();
        Ok(response.map(|response| match response {
            ReadResourceResponse::Complete(mut result) => {
                for contents in &mut result.contents {
                    rename_contents(contents, &inner, &outer);
                }
                ReadResourceResponse::Complete(result)
            }
            other => other,
        }))
    }

    async fn get_prompt(&self, name: &str, ctx: &Context) -> Result<Option<Prompt>, RequestError> {
        let inner = self.namespace.inner_name(name);
        let found = inner.map(|inner| self.inner.get_prompt(inner, ctx));
        let found = OptionFuture::from(found).await.transpose()?.flatten();
        crate::transforms::checks::rename(|key| self.namespace.name(key));
        Ok(found.map(|mut prompt| {
            name.clone_into(&mut prompt.name);
            prompt
        }))
    }

    async fn list_prompts(&self, ctx: &Context) -> Result<Vec<Prompt>, RequestError> {
        let mut prompts = self.inner.list_prompts(ctx).await?;
        crate::transforms::checks::rename(|key| self.namespace.name(key));
        for prompt in &mut prompts {
            prompt.name = self.namespace.name(&prompt.name);
        }
        Ok(prompts)
    }

    async fn render_prompt(
        &self,
        mut params: GetPromptRequestParams,
        ctx: Context,
    ) -> Result<Option<GetPromptResponse>, RequestError> {
        // Dispatch looks a prompt up before it renders it, so only a caller
        // that skips the lookup names one outside the namespace.
        let inner = self.namespace.inner_name(&params.name).map(str::to_owned);
        let render = inner.map(|inner| {
            params.name = inner;
            self.inner.render_prompt(params, ctx)
        });
        let response = OptionFuture::from(render).await.transpose()?.flatten();
        Ok(response.map(|response| match response {
            GetPromptResponse::Complete(mut result) => {
                for message in &mut result.messages {
                    self.namespace
                        .links_in(std::slice::from_mut(&mut message.content));
                }
                GetPromptResponse::Complete(result)
            }
            other => other,
        }))
    }

    fn start(&self) -> impl Future<Output = Result<(), crate::extension::StartError>> + Send {
        self.inner.start()
    }

    fn stop(&self) -> impl Future<Output = ()> + Send {
        self.inner.stop()
    }
}

/// Gives contents read at `inner` the URI the client read, `outer`.
/// Contents at any other URI keep theirs.
pub(crate) fn rename_contents(contents: &mut ResourceContents, inner: &str, outer: &str) {
    if let ResourceContents::TextResourceContents { uri, .. }
    | ResourceContents::BlobResourceContents { uri, .. } = contents
        && uri == inner
    {
        outer.clone_into(uri);
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::Namespace;

    #[rstest]
    #[case::scheme("data://info", "data://math/info")]
    #[case::path("file:///etc/hosts", "file://math//etc/hosts")]
    #[case::no_scheme("urn:example:config", "urn:example:config")]
    #[case::empty_scheme("://x", "://x")]
    fn uris_take_the_prefix_after_the_scheme(#[case] uri: &str, #[case] namespaced: &str) {
        let math = Namespace::new("math");

        assert_eq!(
            (math.uri(uri), math.inner_uri(namespaced)),
            (namespaced.to_owned(), Some(uri.to_owned()))
        );
    }

    #[rstest]
    #[case::other_namespace("data://stats/info")]
    #[case::prefix_without_slash("data://mathinfo")]
    fn uris_outside_the_namespace_have_no_inner_uri(#[case] uri: &str) {
        assert_eq!(Namespace::new("math").inner_uri(uri), None);
    }

    #[rstest]
    #[case::inside("math_add", Some("add"))]
    #[case::other("stats_add", None)]
    #[case::no_separator("mathadd", None)]
    fn names_outside_the_namespace_have_no_inner_name(
        #[case] name: &str,
        #[case] inner: Option<&str>,
    ) {
        assert_eq!(Namespace::new("math").inner_name(name), inner);
    }
}
