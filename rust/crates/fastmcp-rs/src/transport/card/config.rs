//! What a server author says about the card.

use std::collections::BTreeMap;

use rmcp::model::{Implementation, ProtocolVersion};
use serde_json::{Map, Value};

use super::{
    Icon, Input, KeyValueInput, Remote, RemoteType, Repository, SCHEMA_URL, ServerCard,
    ServerCardError,
};

/// The parts of a [`ServerCard`] that the server cannot work out for itself.
///
/// The server fills in the rest from what `server/discover` reports: the
/// card's `version` is the server's version, and its remote's
/// `supportedProtocolVersions` are the versions the server speaks.  The
/// remote's `url` is the one set with [`url`](Self::url), or, when none is
/// set, the URL the request for the card used.
#[derive(Clone, Debug, PartialEq)]
pub struct ServerCardConfig {
    name: String,
    description: String,
    title: Option<String>,
    website_url: Option<String>,
    repository: Option<Repository>,
    icons: Vec<Icon>,
    url: Option<String>,
    headers: Vec<KeyValueInput>,
    variables: BTreeMap<String, Input>,
    extensions_info: BTreeMap<String, Map<String, Value>>,
    meta: Map<String, Value>,
}

impl ServerCardConfig {
    /// A card for the server `name`, in reverse-DNS form such as
    /// `com.example/weather`, that does what `description` says in at most
    /// 100 characters.  Serving checks both, and fails with
    /// [`Error::InvalidServerCard`](crate::Error::InvalidServerCard) when
    /// one is not valid.
    pub fn new(name: impl Into<String>, description: impl Into<String>) -> Self {
        Self {
            name: name.into(),
            description: description.into(),
            title: None,
            website_url: None,
            repository: None,
            icons: Vec::new(),
            url: None,
            headers: Vec::new(),
            variables: BTreeMap::new(),
            extensions_info: BTreeMap::new(),
            meta: Map::new(),
        }
    }

    /// A name for display.
    #[must_use]
    pub fn title(mut self, title: impl Into<String>) -> Self {
        self.title = Some(title.into());
        self
    }

    /// The server's home page or documentation.
    #[must_use]
    pub fn website_url(mut self, url: impl Into<String>) -> Self {
        self.website_url = Some(url.into());
        self
    }

    /// Where the server's source code is.
    #[must_use]
    pub fn repository(mut self, repository: Repository) -> Self {
        self.repository = Some(repository);
        self
    }

    /// Adds an icon.
    #[must_use]
    pub fn icon(mut self, icon: Icon) -> Self {
        self.icons.push(icon);
        self
    }

    /// The public URL of the MCP endpoint, such as
    /// `https://example.com/mcp`, which may hold `{variable}` placeholders.
    /// Without it the card names the URL of the request for the card, with
    /// the scheme the server sees and the `Host` header; behind a proxy
    /// that ends TLS or rewrites `Host`, or on a public bind, set it, because a
    /// card is cached and a client connects to what it names.  The `Host` must
    /// be a plain authority, or the request for the card gets 400, and
    /// `X-Forwarded-*` headers are ignored.
    #[must_use]
    pub fn url(mut self, url: impl Into<String>) -> Self {
        self.url = Some(url.into());
        self
    }

    /// Adds a header the endpoint requires or accepts, so that a client can
    /// ask its user for the value.
    #[must_use]
    pub fn header(mut self, header: KeyValueInput) -> Self {
        self.headers.push(header);
        self
    }

    /// Describes the variable that the `{name}` placeholder in the URL or a
    /// header's value stands for.
    #[must_use]
    pub fn variable(mut self, name: impl Into<String>, input: Input) -> Self {
        self.variables.insert(name.into(), input);
        self
    }

    /// Information that the extension `identifier` defines for this
    /// endpoint, such as the keys that verify its webhooks.  It does not
    /// say the server supports the extension.
    #[must_use]
    pub fn extension_info(
        mut self,
        identifier: impl Into<String>,
        info: Map<String, Value>,
    ) -> Self {
        self.extensions_info.insert(identifier.into(), info);
        self
    }

    /// Vendor-specific data under a reverse-DNS `key`.
    #[must_use]
    pub fn meta(mut self, key: impl Into<String>, value: impl Into<Value>) -> Self {
        self.meta.insert(key.into(), value.into());
        self
    }

    /// Whether the card names the endpoint's URL itself, so that it does not
    /// depend on the request.
    pub(super) fn has_url(&self) -> bool {
        self.url.is_some()
    }

    /// The card for a server that reports `server` and `versions` from
    /// `server/discover`, with `request_url` for the endpoint when the
    /// configuration sets none.
    pub(crate) fn card(
        &self,
        server: &Implementation,
        versions: &[ProtocolVersion],
        request_url: &str,
    ) -> ServerCard {
        let remote = Remote {
            kind: RemoteType::StreamableHttp,
            url: self.url.clone().unwrap_or_else(|| request_url.to_owned()),
            headers: keep(&self.headers, self.headers.is_empty()),
            variables: keep(&self.variables, self.variables.is_empty()),
            supported_protocol_versions: Some(
                versions.iter().map(|v| v.as_str().to_owned()).collect(),
            ),
            extensions_info: keep(&self.extensions_info, self.extensions_info.is_empty()),
        };
        ServerCard {
            schema: SCHEMA_URL.to_owned(),
            name: self.name.clone(),
            version: server.version.clone(),
            description: self.description.clone(),
            title: self.title.clone(),
            website_url: self.website_url.clone(),
            repository: self.repository.clone(),
            icons: keep(&self.icons, self.icons.is_empty()),
            remotes: Some(vec![remote]),
            meta: keep(&self.meta, self.meta.is_empty()),
        }
    }

    /// Checks the card this configuration makes for `server`, so that a
    /// configuration that cannot give a valid card fails at startup.
    pub(crate) fn check(
        &self,
        server: &Implementation,
        versions: &[ProtocolVersion],
    ) -> Result<(), ServerCardError> {
        self.card(server, versions, "http://localhost/mcp")
            .validate()
    }
}

/// A copy of `collection` unless it is `empty`, which a card leaves out.
fn keep<C: Clone>(collection: &C, empty: bool) -> Option<C> {
    (!empty).then(|| collection.clone())
}
