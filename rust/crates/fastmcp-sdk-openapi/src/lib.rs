//! Serve an `OpenAPI` 3.0 or 3.1 document through a `FastMCP` provider.
//! Use [`from_openapi`] for a standalone server or [`OpenApi::provider`] to
//! add the operations to an existing one.
mod body;
mod document;
mod request;
mod response;
mod routing;
mod schema;
use response::Execute;

use fastmcp::{
    Context, FastMCP,
    middleware::{DereferenceRefsMiddleware, RequestError},
    protocol::{Resource, ResourceTemplate, Tool},
    providers::Provider,
};
use reqwest::{Client, ClientBuilder, Url};
pub use routing::{Component, Kind, Route, RouteMap};
use serde_json::Value;
use std::{collections::BTreeMap, time::Duration};

/// An invalid document or HTTP configuration.
#[derive(Debug, thiserror::Error)]
pub enum Error {
    /// The document is not a supported specification.
    #[error("expected an OpenAPI 3.0 or 3.1 document")]
    Version,
    /// The document does not match the `OpenAPI` model.
    #[error("invalid OpenAPI document: {0}")]
    Document(#[from] serde_json::Error),
    /// A reference could not be resolved locally.
    #[error("invalid or external OpenAPI reference: {0}")]
    Reference(String),
    /// The base URL must designate a fixed upstream.
    #[error("expected an absolute HTTP(S) base URL without credentials, query or fragment")]
    BaseUrl,
    /// The HTTP client could not be built.
    #[error("cannot build HTTP client: {0}")]
    Client(#[from] reqwest::Error),
}

type MapRoute = dyn Fn(Route<'_>, Kind) -> Kind + Send + Sync;
type Customize = dyn Fn(Route<'_>, Component<'_>) + Send + Sync;

/// Configuration shared by the provider's operations.
#[must_use]
pub struct OpenApi {
    base: String,
    client: ClientBuilder,
    timeout: Duration,
    limit: usize,
    routes: Vec<RouteMap>,
    map_route: Option<Box<MapRoute>>,
    customize: Option<Box<Customize>>,
    names: BTreeMap<String, String>,
    tags: Vec<String>,
    permissive: bool,
    forwarded: Option<Vec<String>>,
}

impl std::fmt::Debug for OpenApi {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("OpenApi")
            .field("routes", &self.routes)
            .field("timeout", &self.timeout)
            .field("limit", &self.limit)
            .finish_non_exhaustive()
    }
}

impl OpenApi {
    /// Pin every operation to this HTTP(S) base URL, including its path prefix.
    pub fn new(base: impl Into<String>) -> Self {
        Self {
            base: base.into(),
            client: Client::builder(),
            timeout: Duration::from_secs(30),
            limit: 1 << 20,
            routes: vec![],
            map_route: None,
            customize: None,
            names: BTreeMap::new(),
            tags: vec![],
            permissive: false,
            forwarded: None,
        }
    }

    /// Configure the upstream HTTP client. Redirects are always disabled.
    pub fn client(mut self, client: ClientBuilder) -> Self {
        self.client = client;
        self
    }

    /// Limit the time to send a request and read its entire response.
    pub fn timeout(mut self, timeout: Duration) -> Self {
        self.timeout = timeout;
        self
    }

    /// Limit the response body in bytes. The default is 1 MiB.
    pub fn max_response_size(mut self, bytes: usize) -> Self {
        self.limit = bytes;
        self
    }

    /// Forward only these names among `FastMCP`'s filtered request headers.
    /// An empty list disables forwarding.
    pub fn forwarded_headers(mut self, names: &[&str]) -> Self {
        self.forwarded = Some(names.iter().map(|name| name.to_ascii_lowercase()).collect());
        self
    }

    /// Apply the first matching rule to each operation. Unmatched operations become tools.
    pub fn route(mut self, route: RouteMap) -> Self {
        self.routes.push(route);
        self
    }

    /// Override the kind selected by the first matching route map.
    pub fn map_route(
        mut self,
        f: impl Fn(Route<'_>, Kind) -> Kind + Send + Sync + 'static,
    ) -> Self {
        self.map_route = Some(Box::new(f));
        self
    }

    /// Edit the generated component before it is registered.
    pub fn customize(
        mut self,
        f: impl Fn(Route<'_>, Component<'_>) + Send + Sync + 'static,
    ) -> Self {
        self.customize = Some(Box::new(f));
        self
    }

    /// Override a component name by operation ID.
    pub fn name(mut self, id: impl Into<String>, name: impl Into<String>) -> Self {
        self.names.insert(id.into(), name.into());
        self
    }

    /// Add a tag to every component.
    pub fn tag(mut self, tag: impl Into<String>) -> Self {
        self.tags.push(tag.into());
        self
    }

    /// Advertise a permissive object schema when the API's output may vary.
    pub fn without_output_validation(mut self) -> Self {
        self.permissive = true;
        self
    }

    /// Compile the operations into a provider.
    ///
    /// # Errors
    /// Returns an error for invalid documents, references, URLs or client settings.
    pub fn provider(self, spec: Value) -> Result<OpenApiProvider, Error> {
        let base = Url::parse(&self.base).map_err(|_| Error::BaseUrl)?;
        if !matches!(base.scheme(), "http" | "https")
            || !base.username().is_empty()
            || base.password().is_some()
            || base.query().is_some()
            || base.fragment().is_some()
        {
            return Err(Error::BaseUrl);
        }
        let components = document::compile(spec, &self)?;
        let client = self
            .client
            .redirect(reqwest::redirect::Policy::none())
            .build()?;
        Ok(OpenApiProvider {
            components,
            base,
            client: Box::new(client),
            timeout: self.timeout,
            limit: self.limit,
            forwarded: self.forwarded,
        })
    }
}

/// A server named after the API, with local schema references inlined for clients.
///
/// # Errors
/// Returns the same errors as [`OpenApi::provider`].
pub fn from_openapi(spec: Value, options: OpenApi) -> Result<FastMCP, Error> {
    let server = FastMCP::new(spec["info"]["title"].as_str().unwrap_or("OpenAPI Server"));
    Ok(server
        .middleware(DereferenceRefsMiddleware::new())
        .add_provider(options.provider(spec)?, None))
}

/// Tools, fixed resources and resource templates served by an HTTP API.
#[derive(Debug)]
pub struct OpenApiProvider {
    components: Components,
    base: Url,
    client: Box<dyn Execute>,
    timeout: Duration,
    limit: usize,
    forwarded: Option<Vec<String>>,
}

#[derive(Default, Debug)]
struct Components {
    tools: Vec<(Tool, Operation)>,
    resources: Vec<(Resource, Operation)>,
    templates: Vec<(ResourceTemplate, Operation)>,
}

#[derive(Debug)]
struct Operation {
    method: reqwest::Method,
    path: String,
    parameters: Vec<(String, oas3::spec::Parameter)>,
    body: Option<Body>,
}

#[derive(Debug)]
struct Body {
    media: String,
    schema: Value,
    whole: Option<String>,
    required: bool,
    encoding: Value,
}

impl Provider for OpenApiProvider {
    async fn call_tool(
        &self,
        params: fastmcp::protocol::CallToolRequestParams,
        ctx: Context,
    ) -> Result<Option<fastmcp::protocol::CallToolResponse>, RequestError> {
        let Some((tool, op)) = self
            .components
            .tools
            .iter()
            .find(|(tool, _)| tool.name == params.name)
        else {
            return Ok(None);
        };
        let reply = self
            .send(
                op,
                params.arguments.unwrap_or_default(),
                &ctx,
                &format!("Error calling tool '{}'", tool.name),
            )
            .await?;
        Ok(Some(reply.tool(tool).into()))
    }

    fn get_resource_template(
        &self,
        uri: &str,
        _: &Context,
    ) -> impl Future<Output = Result<Option<ResourceTemplate>, RequestError>> + Send {
        std::future::ready(Ok(self
            .components
            .templates
            .iter()
            .find(|(t, op)| t.uri_template == uri || op.matches(&t.uri_template, uri).is_some())
            .map(|(t, _)| t.clone())))
    }

    async fn read_resource(
        &self,
        params: fastmcp::protocol::ReadResourceRequestParams,
        ctx: Context,
    ) -> Result<Option<fastmcp::protocol::ReadResourceResponse>, RequestError> {
        let uri = &params.uri;
        let (op, mime, args) = if let Some((resource, op)) = self
            .components
            .resources
            .iter()
            .find(|(r, _)| r.uri == *uri)
        {
            (op, resource.mime_type.as_deref(), serde_json::Map::new())
        } else if let Some(found) = self.components.templates.iter().find_map(|(t, op)| {
            op.matches(&t.uri_template, uri)
                .map(|args| (op, t.mime_type.as_deref(), args))
        }) {
            found
        } else {
            return Ok(None);
        };
        let subject = format!("Error reading resource '{uri}'");
        let reply = self.send(op, args, &ctx, &subject).await?;
        Ok(Some(reply.resource(uri, mime, &ctx, &subject)?.into()))
    }

    fn list_tools(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<Tool>, RequestError>> + Send {
        std::future::ready(Ok(self
            .components
            .tools
            .iter()
            .map(|(t, _)| t.clone())
            .collect()))
    }

    fn list_resources(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<Resource>, RequestError>> + Send {
        std::future::ready(Ok(self
            .components
            .resources
            .iter()
            .map(|(r, _)| r.clone())
            .collect()))
    }

    fn list_resource_templates(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<ResourceTemplate>, RequestError>> + Send {
        std::future::ready(Ok(self
            .components
            .templates
            .iter()
            .map(|(t, _)| t.clone())
            .collect()))
    }
}

#[cfg(test)]
mod calls;

#[cfg(doctest)]
#[doc = include_str!("../../../docs/openapi.md")]
struct Guide;
