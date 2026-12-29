//! The constraints of the Server Card JSON Schema.

use super::{Icon, KeyValueInput, Remote, Repository, SCHEMA_URL, ServerCard};

/// A card that breaks a constraint of the Server Card schema.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
#[error("server card {field}: {reason}")]
pub struct ServerCardError {
    field: &'static str,
    reason: &'static str,
}

impl ServerCardError {
    fn new(field: &'static str, reason: &'static str) -> Self {
        Self { field, reason }
    }

    /// The JSON name of the field that is wrong.
    pub fn field(&self) -> &str {
        self.field
    }
}

type Check = Result<(), ServerCardError>;

fn require(ok: bool, field: &'static str, reason: &'static str) -> Check {
    ok.then_some(()).ok_or(ServerCardError::new(field, reason))
}

fn length(text: &str, field: &'static str, max: usize, reason: &'static str) -> Check {
    let count = text.chars().count();
    require((1..=max).contains(&count), field, reason)
}

impl ServerCard {
    /// Checks the constraints of the extension's `schema.json`: the
    /// `$schema` value, the shape and length of `name`, `description`, and
    /// `title`, a `version` that is not a range, and the form of each
    /// remote's URL and of the keys of its `extensionsInfo`.
    ///
    /// # Errors
    ///
    /// Returns the first constraint the card breaks.
    pub fn validate(&self) -> Result<(), ServerCardError> {
        require(
            self.schema == SCHEMA_URL,
            "$schema",
            "it must be the v1 server card schema URL",
        )?;
        name(&self.name)?;
        version(&self.version)?;
        length(
            &self.description,
            "description",
            100,
            "it must have 1 to 100 characters",
        )?;
        if let Some(title) = &self.title {
            length(title, "title", 100, "it must have 1 to 100 characters")?;
        }
        if let Some(url) = &self.website_url {
            require(is_uri(url), "websiteUrl", "it must be a URI")?;
        }
        self.repository.iter().try_for_each(repository)?;
        self.icons.iter().flatten().try_for_each(icon)?;
        self.remotes.iter().flatten().try_for_each(remote)
    }
}

fn name(name: &str) -> Check {
    let count = name.chars().count();
    require(
        (3..=200).contains(&count),
        "name",
        "it must have 3 to 200 characters",
    )?;
    let namespace = |c: char| c.is_ascii_alphanumeric() || c == '.' || c == '-';
    let local = |c: char| c.is_ascii_alphanumeric() || matches!(c, '.' | '_' | '-');
    let shaped = name.split_once('/').is_some_and(|(left, right)| {
        !left.is_empty()
            && !right.is_empty()
            && left.chars().all(namespace)
            && right.chars().all(local)
    });
    require(
        shaped,
        "name",
        "it must be a namespace, a slash, and a name, such as com.example/weather",
    )
}

fn version(version: &str) -> Check {
    require(
        (1..=255).contains(&version.len()),
        "version",
        "it must have 1 to 255 characters",
    )?;
    let range = version.starts_with(['^', '~', '<', '>', '='])
        || version.contains(char::is_whitespace)
        || version.contains('*')
        || version
            .split('.')
            .any(|part| part.eq_ignore_ascii_case("x"));
    require(!range, "version", "it must be a version, not a range")
}

fn is_uri(text: &str) -> bool {
    !text.contains(char::is_whitespace)
        && text
            .split_once(':')
            .is_some_and(|(scheme, rest)| !scheme.is_empty() && !rest.is_empty())
}

fn repository(repository: &Repository) -> Check {
    require(
        is_uri(&repository.url),
        "repository.url",
        "it must be a URI",
    )?;
    require(
        !repository.source.is_empty(),
        "repository.source",
        "it must not be empty",
    )
}

fn icon(icon: &Icon) -> Check {
    require(is_uri(&icon.src), "icons.src", "it must be a URI")
}

/// A URL template: `http://` or `https://` and no whitespace, or a
/// `{variable}` placeholder that starts it.
fn remote_url(url: &str) -> Check {
    let placeholder = url.strip_prefix('{').is_some_and(|rest| {
        rest.split_once('}').is_some_and(|(name, _)| {
            let mut chars = name.chars();
            chars
                .next()
                .is_some_and(|c| c.is_ascii_alphabetic() || c == '_')
                && chars.all(|c| c.is_ascii_alphanumeric() || c == '_')
        })
    });
    let host = url
        .strip_prefix("http://")
        .or_else(|| url.strip_prefix("https://"));
    let absolute = host.is_some_and(|rest| !rest.is_empty());
    let shaped = (absolute || placeholder) && !url.contains(char::is_whitespace);
    require(
        shaped,
        "remotes.url",
        "it must start with http://, https://, or a {variable}, and have no spaces",
    )
}

fn remote(remote: &Remote) -> Check {
    remote_url(&remote.url)?;
    remote.headers.iter().flatten().try_for_each(header)?;
    let keyed = remote.extensions_info.iter().flatten();
    require(
        keyed.clone().all(|(key, _)| key.contains('/')),
        "remotes.extensionsInfo",
        "each key must have a prefix, such as io.modelcontextprotocol/events",
    )
}

fn header(header: &KeyValueInput) -> Check {
    require(
        !header.name.is_empty(),
        "remotes.headers.name",
        "it must not be empty",
    )
}
