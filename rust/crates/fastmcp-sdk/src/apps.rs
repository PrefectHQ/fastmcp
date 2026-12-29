//! MCP Apps: tools that hosts render with an HTML user interface.
//!
//! A tool links to its interface with [`Tool::ui`](crate::tools::Tool::ui)
//! or `#[tool(ui = "..")]`, naming a `ui://` resource that serves the HTML.
//! A server with either advertises the MCP Apps extension.  An
//! [`AppConfig`] sets the rest of `_meta.ui`: the page's Content Security
//! Policy, the browser features it asks for, its origin, and its border.

use serde::{Serialize, Serializer, ser::SerializeMap};
use serde_json::{Value, json};

use crate::{FastMCP, protocol};

/// The MIME type of an MCP Apps HTML resource.  A `ui://` resource has it
/// unless the resource names another.
pub const UI_MIME_TYPE: &str = "text/html;profile=mcp-app";

/// The MCP Apps extension's identifier in `capabilities.extensions`.
pub const UI_EXTENSION_ID: &str = "io.modelcontextprotocol/ui";

/// How a tool or a resource takes part in MCP Apps: the typed form of the
/// `_meta.ui` entries that apply to both.  The Python library calls it
/// `AppConfig` too.
///
/// Set it with [`Tool::app`](crate::tools::Tool::app) or
/// [`Resource::app`](crate::resources::Resource::app).  Only the fields you
/// set are sent.  The two fields that apply to tools alone, the page and
/// the audience, are set with [`Tool::ui`](crate::tools::Tool::ui) and
/// [`Tool::visibility`](crate::tools::Tool::visibility), so a resource,
/// which is the page itself, cannot set them.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct AppConfig {
    #[serde(skip_serializing_if = "Option::is_none")]
    csp: Option<AppCsp>,
    #[serde(skip_serializing_if = "Option::is_none")]
    permissions: Option<AppPermissions>,
    #[serde(skip_serializing_if = "Option::is_none")]
    domain: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    prefers_border: Option<bool>,
}

impl AppConfig {
    /// A configuration with nothing set, which still marks the component
    /// as part of an app.
    pub fn new() -> Self {
        Self::default()
    }

    /// The origins the page may contact or load from.
    #[must_use]
    pub fn csp(mut self, csp: AppCsp) -> Self {
        self.csp = Some(csp);
        self
    }

    /// The browser features the page asks the host for.
    #[must_use]
    pub fn permissions(mut self, permissions: AppPermissions) -> Self {
        self.permissions = Some(permissions);
        self
    }

    /// The dedicated origin the host serves the page from.
    #[must_use]
    pub fn domain(mut self, domain: impl Into<String>) -> Self {
        self.domain = Some(domain.into());
        self
    }

    /// Whether the page wants a visible border.  Without it the host
    /// decides.
    #[must_use]
    pub fn prefers_border(mut self, prefers: bool) -> Self {
        self.prefers_border = Some(prefers);
        self
    }

    /// The `_meta` that carries this configuration.
    pub(crate) fn into_meta(self) -> protocol::JsonObject {
        let mut meta = protocol::JsonObject::new();
        meta.insert("ui".to_owned(), json!(self));
        meta
    }
}

/// The Content Security Policy of an app: the origins its sandboxed frame
/// may use.  A host builds the policy header from it.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
#[expect(
    clippy::struct_field_names,
    reason = "the fields are named after the extension's keys"
)]
pub struct AppCsp {
    #[serde(skip_serializing_if = "Option::is_none")]
    connect_domains: Option<Vec<String>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    resource_domains: Option<Vec<String>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    frame_domains: Option<Vec<String>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    base_uri_domains: Option<Vec<String>>,
}

impl AppCsp {
    /// A policy that lists no origins.
    pub fn new() -> Self {
        Self::default()
    }

    /// The origins for fetch, XHR, and WebSocket (`connect-src`).
    #[must_use]
    pub fn connect_domains<S: Into<String>>(
        mut self,
        domains: impl IntoIterator<Item = S>,
    ) -> Self {
        self.connect_domains = Some(strings(domains));
        self
    }

    /// The origins for scripts, images, styles, and fonts.
    #[must_use]
    pub fn resource_domains<S: Into<String>>(
        mut self,
        domains: impl IntoIterator<Item = S>,
    ) -> Self {
        self.resource_domains = Some(strings(domains));
        self
    }

    /// The origins for nested frames (`frame-src`).
    #[must_use]
    pub fn frame_domains<S: Into<String>>(mut self, domains: impl IntoIterator<Item = S>) -> Self {
        self.frame_domains = Some(strings(domains));
        self
    }

    /// The base URIs the document may set (`base-uri`).
    #[must_use]
    pub fn base_uri_domains<S: Into<String>>(
        mut self,
        domains: impl IntoIterator<Item = S>,
    ) -> Self {
        self.base_uri_domains = Some(strings(domains));
        self
    }
}

fn strings<S: Into<String>>(values: impl IntoIterator<Item = S>) -> Vec<String> {
    values.into_iter().map(Into::into).collect()
}

/// The browser features an app asks the host to grant its sandboxed frame.
/// A host may refuse, so the page checks for a feature before it uses it.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
#[expect(
    clippy::struct_excessive_bools,
    reason = "each feature is asked for or not, independently of the others"
)]
pub struct AppPermissions {
    camera: bool,
    microphone: bool,
    geolocation: bool,
    clipboard_write: bool,
}

impl AppPermissions {
    /// Asks for no features.
    pub fn new() -> Self {
        Self::default()
    }

    /// Asks for the camera.
    #[must_use]
    pub fn camera(mut self) -> Self {
        self.camera = true;
        self
    }

    /// Asks for the microphone.
    #[must_use]
    pub fn microphone(mut self) -> Self {
        self.microphone = true;
        self
    }

    /// Asks for the device's location.
    #[must_use]
    pub fn geolocation(mut self) -> Self {
        self.geolocation = true;
        self
    }

    /// Asks to write to the clipboard.
    #[must_use]
    pub fn clipboard_write(mut self) -> Self {
        self.clipboard_write = true;
        self
    }
}

/// Writes each requested feature as an empty object, which is how the
/// extension asks for one.
impl Serialize for AppPermissions {
    fn serialize<S: Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        let features = [
            ("camera", self.camera),
            ("microphone", self.microphone),
            ("geolocation", self.geolocation),
            ("clipboardWrite", self.clipboard_write),
        ];
        let mut map = serializer.serialize_map(None)?;
        for (feature, _) in features.into_iter().filter(|(_, on)| *on) {
            map.serialize_entry(feature, &json!({}))?;
        }
        map.end()
    }
}

/// An audience of an MCP Apps tool, for
/// [`Tool::visibility`](crate::tools::Tool::visibility).
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum AppVisibility {
    /// The model calls the tool.
    Model,
    /// The app's own page calls the tool.
    App,
}

/// Whether a component with this `_meta` belongs on a surface the model
/// reads directly, such as a search result or a tool catalog.  A component
/// whose `_meta.ui.visibility` is a list without `"model"` is for the
/// app's page only; any other component is visible.  This is audience
/// filtering, not authorization: a direct call still reaches the
/// component.
pub fn model_visible(meta: Option<&protocol::MetaObject>) -> bool {
    let visibility = meta
        .and_then(|meta| meta.0.get("ui"))
        .and_then(|ui| ui.get("visibility"))
        .and_then(Value::as_array);
    visibility.is_none_or(|audiences| audiences.contains(&json!("model")))
}

/// A tool that links to an app page that nothing serves, from
/// [`FastMCP::unserved_app_links`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct AppLink {
    /// The tool's name.
    pub tool: String,
    /// The page's URI.
    pub uri: String,
}

impl std::fmt::Display for AppLink {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(
            f,
            "tool {:?} links to {:?}, which no resource serves",
            self.tool, self.uri
        )
    }
}

impl FastMCP {
    /// The tools that link to an app page that no resource or resource
    /// template of this server serves, sorted by tool name; empty when
    /// every link resolves.  A host fetches the page when it first shows
    /// the tool, so a missing page shows up late and far from its cause;
    /// call this in a test or at startup to find it early.
    pub fn unserved_app_links(&self) -> Vec<AppLink> {
        let handle = self.handle();
        let components = handle.read();
        let mut unserved: Vec<AppLink> = (components.tools.iter())
            .filter_map(|tool| {
                let tool = tool.definition();
                let uri = page(tool)?.to_owned();
                let served = components.resources.find(&uri, |_| true).is_ok();
                (!served).then(|| AppLink {
                    tool: tool.name.to_string(),
                    uri,
                })
            })
            .collect();
        unserved.sort_by(|a, b| a.tool.cmp(&b.tool));
        unserved
    }
}

/// The page a tool links to in `_meta.ui.resourceUri`.
pub(crate) fn page(tool: &protocol::Tool) -> Option<&str> {
    let meta = tool.meta.as_ref()?;
    meta.0.get("ui")?.get("resourceUri")?.as_str()
}

/// Why `uri` cannot be an app page, when it is not a `ui://` URI.
pub(crate) fn check_page(uri: &str) -> Result<(), String> {
    if is_ui(uri) {
        return Ok(());
    }
    Err(format!("app page {uri:?} must use the ui:// scheme"))
}

/// Extension entries to merge into `capabilities.extensions`: the MCP Apps
/// entry when any tool links to an interface or any resource is a `ui://`
/// resource, and nothing otherwise.
pub(crate) fn extensions(
    tools: &[protocol::Tool],
    resources: &[protocol::Resource],
) -> Vec<(String, Value)> {
    let linked = tools
        .iter()
        .filter_map(|tool| tool.meta.as_ref())
        .any(|meta| meta.0.contains_key("ui"));
    let served = resources.iter().any(|resource| is_ui(&resource.uri));
    let entry = json!({ "mimeTypes": [UI_MIME_TYPE] });
    (linked || served)
        .then_some((UI_EXTENSION_ID.to_owned(), entry))
        .into_iter()
        .collect()
}

/// The `_meta` value a tool with `ui = uri` carries.
pub(crate) fn tool_meta(uri: &str) -> Value {
    json!({ "ui": { "resourceUri": uri } })
}

/// The MIME type a resource at `uri` has when it names none.
pub(crate) fn default_mime_type(uri: &str) -> Option<&'static str> {
    is_ui(uri).then_some(UI_MIME_TYPE)
}

fn is_ui(uri: &str) -> bool {
    uri.get(..5)
        .is_some_and(|scheme| scheme.eq_ignore_ascii_case("ui://"))
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::{Value, json};

    use super::{
        AppConfig, AppCsp, AppLink, AppPermissions, check_page, default_mime_type, model_visible,
    };
    use crate::{
        Context, FastMCP,
        client::Client,
        protocol::{JsonObject, MetaObject},
        resources::{Params, Resource},
        tools::Tool,
    };

    #[rstest]
    #[case::ui("ui://weather/dashboard", Some("text/html;profile=mcp-app"))]
    #[case::upper("UI://weather", Some("text/html;profile=mcp-app"))]
    #[case::other("config://app", None)]
    #[case::short("ui:", None)]
    fn ui_resources_default_to_the_app_mime_type(
        #[case] uri: &str,
        #[case] mime_type: Option<&str>,
    ) {
        assert_eq!(default_mime_type(uri), mime_type);
    }

    #[rstest]
    #[case::empty(AppConfig::new(), json!({ "ui": {} }))]
    #[case::domain(AppConfig::new().domain("a.example"), json!({ "ui": { "domain": "a.example" } }))]
    #[case::border(AppConfig::new().prefers_border(false), json!({ "ui": { "prefersBorder": false } }))]
    #[case::csp(
        AppConfig::new().csp(
            AppCsp::new()
                .connect_domains(["https://api.example"])
                .resource_domains(["https://cdn.example"])
                .frame_domains(["https://frame.example"])
                .base_uri_domains(["https://base.example"])
        ),
        json!({ "ui": { "csp": {
            "connectDomains": ["https://api.example"],
            "resourceDomains": ["https://cdn.example"],
            "frameDomains": ["https://frame.example"],
            "baseUriDomains": ["https://base.example"],
        } } })
    )]
    #[case::empty_csp(AppConfig::new().csp(AppCsp::new()), json!({ "ui": { "csp": {} } }))]
    #[case::permissions(
        AppConfig::new().permissions(
            AppPermissions::new().camera().microphone().geolocation().clipboard_write()
        ),
        json!({ "ui": { "permissions": {
            "camera": {}, "microphone": {}, "geolocation": {}, "clipboardWrite": {}
        } } })
    )]
    #[case::one_permission(
        AppConfig::new().permissions(AppPermissions::new().clipboard_write()),
        json!({ "ui": { "permissions": { "clipboardWrite": {} } } })
    )]
    fn a_config_sends_only_what_it_sets(#[case] config: AppConfig, #[case] meta: Value) {
        assert_eq!(Value::Object(config.into_meta()), meta);
    }

    fn meta(value: Value) -> MetaObject {
        MetaObject(serde_json::from_value(value).unwrap())
    }

    #[rstest]
    #[case::no_meta(None, true)]
    #[case::no_ui(Some(json!({ "a": 1 })), true)]
    #[case::no_visibility(Some(json!({ "ui": { "resourceUri": "ui://a" } })), true)]
    #[case::not_a_list(Some(json!({ "ui": { "visibility": "app" } })), true)]
    #[case::model(Some(json!({ "ui": { "visibility": ["model", "app"] } })), true)]
    #[case::app_only(Some(json!({ "ui": { "visibility": ["app"] } })), false)]
    #[case::nobody(Some(json!({ "ui": { "visibility": [] } })), false)]
    fn visibility_without_the_model_hides_a_component_from_it(
        #[case] value: Option<Value>,
        #[case] visible: bool,
    ) {
        assert_eq!(model_visible(value.map(meta).as_ref()), visible);
    }

    #[rstest]
    #[case::ui("ui://a/b", Ok(()))]
    #[case::upper("UI://a", Ok(()))]
    #[case::https("https://a/b", Err("app page \"https://a/b\" must use the ui:// scheme".to_owned()))]
    fn an_app_page_must_be_a_ui_uri(#[case] uri: &str, #[case] checked: Result<(), String>) {
        assert_eq!(check_page(uri), checked);
    }

    fn tool(name: &str) -> Tool {
        Tool::new(name, |_: Context, _: JsonObject| async {})
    }

    fn page(uri: &str) -> Resource {
        Resource::new(uri, |_: Context, _: Params| async { "<p>page</p>" }).unwrap()
    }

    #[tokio::test]
    async fn links_to_pages_nothing_serves_are_reported() {
        let mcp = FastMCP::new("s")
            .tool(tool("zeta").ui("ui://gone/z"))
            .tool(tool("served").ui("ui://pages/served"))
            .tool(tool("templated").ui("ui://pages/by/name"))
            .tool(tool("alpha").ui("ui://gone/a"))
            .tool(tool("plain"))
            .resource(page("ui://pages/served"))
            .resource(page("ui://pages/by/{name}"));
        let client = Client::connect(&mcp).await.unwrap();

        let unserved = mcp.unserved_app_links();
        let called = client.call_tool_raw("served", json!({})).await.unwrap();
        let read = client.read_resource("ui://pages/served").await.unwrap();

        assert_eq!(
            (unserved, called.is_error, read.contents.len()),
            (
                vec![
                    AppLink {
                        tool: "alpha".to_owned(),
                        uri: "ui://gone/a".to_owned()
                    },
                    AppLink {
                        tool: "zeta".to_owned(),
                        uri: "ui://gone/z".to_owned()
                    },
                ],
                Some(false),
                1
            )
        );
        client.close().await.unwrap();
    }

    #[test]
    fn an_unserved_link_names_the_tool_and_the_page() {
        let link = AppLink {
            tool: "show".to_owned(),
            uri: "ui://missing".to_owned(),
        };

        assert_eq!(
            link.to_string(),
            r#"tool "show" links to "ui://missing", which no resource serves"#
        );
    }
}
