//! Serving skills over `skills/list`, `skills/get`, and `skill://` resources.
//!
//! The skills extension advertises the capability and serves the two
//! methods.  The files are resources, which the resources module serves.

use std::sync::Arc;

use base64::{Engine, engine::general_purpose::STANDARD};

use super::{Skill, wire};
use crate::{
    Context, FastMCP, ProtocolError,
    extension::{Method, ServerExtension},
    protocol::{self, GetSkillRequestParams, PaginatedRequestParams, SKILLS_EXTENSION_ID},
    server::{
        changes::Changed,
        pagination::{hinted, hints, page, paged},
    },
};

impl FastMCP {
    /// Serves a skill at `skill://<name>/`.  A skill with the same name
    /// replaces the earlier one, files and all.  The first skill registers
    /// the skills extension, so serving fails with
    /// [`Error::InvalidExtension`](crate::Error::InvalidExtension) when
    /// another extension has its identifier.
    #[must_use]
    pub fn skill(self, skill: Skill) -> Self {
        let handle = self.handle();
        let first = handle.update(Changed::RESOURCES, |components| {
            let first = components.skills.is_empty();
            components.skills.add(skill);
            first
        });
        if first {
            self.add_extension(Arc::new(SkillsExtension), false);
        }
        self
    }

    /// Serves skills.
    #[must_use]
    pub fn skills(self, skills: impl IntoIterator<Item = Skill>) -> Self {
        skills.into_iter().fold(self, Self::skill)
    }
}

/// The skills extension (SEP-2640): `skills/list` and `skills/get` over the
/// server's skills.
struct SkillsExtension;

impl ServerExtension for SkillsExtension {
    fn identifier(&self) -> &str {
        SKILLS_EXTENSION_ID
    }

    fn methods(&self) -> Vec<Method> {
        vec![
            Method::new("skills/list", list),
            Method::new("skills/get", get),
        ]
    }
}

/// One page of the skills, sorted by URI.
async fn list(
    ctx: Context,
    request: Option<PaginatedRequestParams>,
) -> Result<protocol::ListSkillsResult, ProtocolError> {
    let components = ctx.server().read();
    let cursor = request.as_ref().and_then(|r| r.cursor.as_deref());
    let skills = components.skills.list();
    paged!(
        protocol::ListSkillsResult,
        page(skills, |skill| &skill.uri, cursor, &components.options)
    )
}

/// The entry of the skill at the request's URI.
async fn get(
    ctx: Context,
    request: GetSkillRequestParams,
) -> Result<protocol::GetSkillResult, ProtocolError> {
    let components = ctx.server().read();
    let result = components.skills.get(&request.uri);
    hinted!(result, hints(&components.options))
}

/// The skills a server serves, in registration order.
/// A replacement takes the place of the one it replaces, as a key of a
/// Python dict does.
#[derive(Clone, Debug, Default)]
pub(crate) struct Registry {
    skills: Vec<Skill>,
}

impl Registry {
    pub(crate) fn add(&mut self, skill: Skill) {
        if let Some(index) = self.skills.iter().position(|s| s.name() == skill.name()) {
            tracing::warn!(skill = skill.name(), "replacing a skill registered earlier");
            self.skills[index] = skill;
            return;
        }
        self.skills.push(skill);
    }

    pub(crate) fn is_empty(&self) -> bool {
        self.skills.is_empty()
    }

    /// Every skill's entry, sorted by URI as the Python port sorts them.
    pub(crate) fn list(&self) -> Vec<protocol::Skill> {
        let mut entries: Vec<_> = self.skills.iter().map(Skill::entry).collect();
        entries.sort_by(|a, b| a.uri.cmp(&b.uri));
        entries
    }

    pub(crate) fn get(&self, uri: &str) -> Result<protocol::GetSkillResult, ProtocolError> {
        let entry = self.list().into_iter().find(|entry| entry.uri == uri);
        let entry =
            entry.ok_or_else(|| ProtocolError::invalid_params(format!("unknown skill: {uri}")))?;
        Ok(protocol::GetSkillResult::new(entry))
    }

    /// Each skill's files, then its `_manifest`, as the Python port lists
    /// them.
    pub(crate) fn resources(&self) -> Vec<protocol::Resource> {
        self.skills.iter().flat_map(resources).collect()
    }

    /// The file or manifest at `uri`, or `None` when no skill serves it.
    pub(crate) fn read(&self, uri: &str) -> Option<protocol::ReadResourceResult> {
        Some(protocol::ReadResourceResult::new(vec![self.contents(uri)?]))
    }

    /// Whether a skill serves `uri`, as one of its files or its manifest.
    pub(crate) fn serves(&self, uri: &str) -> bool {
        self.contents(uri).is_some()
    }

    /// The contents at `uri`, found as Python's `_locate` finds them: the
    /// decoded URI names a skill and then a file in it.
    fn contents(&self, uri: &str) -> Option<protocol::ResourceContents> {
        let decoded = wire::unquote(uri.strip_prefix("skill://")?)?;
        let (skill, path) = self.skills.iter().find_map(|skill| {
            let path = decoded.strip_prefix(skill.name())?.strip_prefix('/')?;
            Some((skill, path))
        })?;
        if path == "_manifest" {
            return Some(text(
                uri,
                MANIFEST_MIME_TYPE,
                wire::manifest(skill.name(), skill.files()),
            ));
        }
        let content = skill.files().get(path)?;
        let mime_type = wire::mime_type(path);
        Some(file_contents(uri, mime_type, content))
    }
}

const MANIFEST_MIME_TYPE: &str = "application/json";

/// A skill file is text when its MIME type is `text/*` and its bytes are
/// UTF-8, and a blob otherwise, as the Python port sends it.
fn file_contents(uri: &str, mime_type: &str, content: &[u8]) -> protocol::ResourceContents {
    match std::str::from_utf8(content) {
        Ok(content) if mime_type.starts_with("text/") => text(uri, mime_type, content.to_owned()),
        _ => protocol::ResourceContents::BlobResourceContents {
            uri: uri.to_owned(),
            mime_type: Some(mime_type.to_owned()),
            blob: STANDARD.encode(content),
            meta: None,
        },
    }
}

fn text(uri: &str, mime_type: &str, text: String) -> protocol::ResourceContents {
    protocol::ResourceContents::TextResourceContents {
        uri: uri.to_owned(),
        mime_type: Some(mime_type.to_owned()),
        text,
        meta: None,
    }
}

fn resources(skill: &Skill) -> Vec<protocol::Resource> {
    let name = skill.name();
    let mut resources: Vec<protocol::Resource> = skill
        .files()
        .keys()
        .map(|path| {
            let resource =
                protocol::Resource::new(wire::file_uri(name, path), format!("{name}/{path}"))
                    .with_mime_type(wire::mime_type(path));
            match path.as_str() {
                "SKILL.md" => resource.with_description(skill.description()),
                _ => resource,
            }
        })
        .collect();
    resources.push(
        protocol::Resource::new(
            wire::file_uri(name, "_manifest"),
            format!("{name}/_manifest"),
        )
        .with_description(format!("File listing for {name}"))
        .with_mime_type(MANIFEST_MIME_TYPE),
    );
    resources
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::{Value, json};

    use crate::{FastMCP, client::Client, server::logs::Logs, skills::Skill};

    fn triage() -> Skill {
        Skill::new("triage", "Sort bugs.", "Check for duplicates.\n")
            .unwrap()
            .file("my notes/a+b.md", "Login goes to Identity.\n")
            .unwrap()
            .file("logo.png", vec![0x89, b'P', b'N', b'G'])
            .unwrap()
            .file("bad.txt", vec![0xff])
            .unwrap()
    }

    async fn connect(mcp: &FastMCP) -> Client {
        Client::connect(mcp).await.unwrap()
    }

    #[tokio::test]
    async fn skills_are_listed_with_their_files() {
        let client = connect(&FastMCP::new("s").skill(triage())).await;

        let skills = client.list_skills().await.unwrap();

        let entry = serde_json::to_value(&skills).unwrap();
        assert_eq!(
            (
                &entry[0]["uri"],
                &entry[0]["frontmatter"],
                entry[0]["resources"]
                    .as_array()
                    .unwrap()
                    .iter()
                    .map(|r| r["uri"].as_str().unwrap())
                    .collect::<Vec<_>>()
            ),
            (
                &json!("skill://triage/SKILL.md"),
                &json!({ "name": "triage", "description": "Sort bugs." }),
                vec![
                    "skill://triage/SKILL.md",
                    "skill://triage/bad.txt",
                    "skill://triage/logo.png",
                    "skill://triage/my%20notes/a%2Bb.md",
                ]
            )
        );
        client.close().await.unwrap();
    }

    /// Python `FastMCP` sorts `skills/list` by URI, so `a-b` comes before `a`:
    /// `-` sorts before the `/` that ends a name.
    #[tokio::test]
    async fn skills_are_listed_in_uri_order() {
        let skill = |name: &str| Skill::new(name, "d", "").unwrap();
        let mcp = FastMCP::new("s").skills([skill("b"), skill("a"), skill("a-b")]);
        let client = connect(&mcp).await;

        let skills = client.list_skills().await.unwrap();

        assert_eq!(
            skills.iter().map(|s| s.uri.as_str()).collect::<Vec<_>>(),
            [
                "skill://a-b/SKILL.md",
                "skill://a/SKILL.md",
                "skill://b/SKILL.md"
            ]
        );
        client.close().await.unwrap();
    }

    /// Every list is sorted by key, so the manifest's `_` puts it between
    /// `SKILL.md` and the lowercase file names.
    #[tokio::test]
    async fn resources_list_the_files_and_the_manifest_in_uri_order() {
        let client = connect(&FastMCP::new("s").skill(triage())).await;

        let resources = client.list_resources().await.unwrap();

        assert_eq!(
            serde_json::to_value(&resources).unwrap(),
            json!([
                { "uri": "skill://triage/SKILL.md", "name": "triage/SKILL.md", "description": "Sort bugs.", "mimeType": "text/markdown" },
                { "uri": "skill://triage/_manifest", "name": "triage/_manifest", "description": "File listing for triage", "mimeType": "application/json" },
                { "uri": "skill://triage/bad.txt", "name": "triage/bad.txt", "mimeType": "text/plain" },
                { "uri": "skill://triage/logo.png", "name": "triage/logo.png", "mimeType": "image/png" },
                { "uri": "skill://triage/my%20notes/a%2Bb.md", "name": "triage/my notes/a+b.md", "mimeType": "text/markdown" },
            ])
        );
        client.close().await.unwrap();
    }

    #[rstest]
    #[case::text("skill://triage/my%20notes/a%2Bb.md", json!({ "uri": "skill://triage/my%20notes/a%2Bb.md", "mimeType": "text/markdown", "text": "Login goes to Identity.\n" }))]
    #[case::binary("skill://triage/logo.png", json!({ "uri": "skill://triage/logo.png", "mimeType": "image/png", "blob": "iVBORw==" }))]
    #[case::text_type_not_utf8("skill://triage/bad.txt", json!({ "uri": "skill://triage/bad.txt", "mimeType": "text/plain", "blob": "/w==" }))]
    #[tokio::test]
    async fn files_are_read_as_text_or_blob(#[case] uri: &str, #[case] expected: Value) {
        let client = connect(&FastMCP::new("s").skill(triage())).await;

        let result = client.read_resource(uri).await.unwrap();

        assert_eq!(
            serde_json::to_value(&result.contents).unwrap(),
            json!([expected])
        );
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn the_manifest_lists_every_file() {
        let skill = Skill::new("a", "d", "").unwrap();
        let client = connect(&FastMCP::new("s").skill(skill)).await;

        let result = client.read_resource("skill://a/_manifest").await.unwrap();

        let manifest: Value = serde_json::from_value(
            serde_json::to_value(&result.contents[0]).unwrap()["text"].clone(),
        )
        .unwrap();
        let manifest: Value = serde_json::from_str(manifest.as_str().unwrap()).unwrap();
        assert_eq!(
            manifest,
            json!({
                "skill": "a",
                "files": [{ "path": "SKILL.md", "size": 31, "hash": "sha256:81f62cc77d0c68059fd131fe5f32e77d8bb35c4ac85145bf09d5e47e2de80378" }],
            })
        );
        client.close().await.unwrap();
    }

    #[rstest]
    #[case::unknown_skill("skill://other/SKILL.md")]
    #[case::unknown_file("skill://triage/missing.md")]
    #[case::name_prefix("skill://triagex/SKILL.md")]
    #[case::not_utf8("skill://triage/%FF")]
    #[tokio::test]
    async fn an_unknown_skill_file_is_not_found(#[case] uri: &str) {
        let client = connect(&FastMCP::new("s").skill(triage())).await;

        let error = client.read_resource(uri).await.unwrap_err();

        assert_eq!(
            error.to_string(),
            format!("unknown resource: {uri} (-32602)")
        );
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn replacing_a_skill_warns_and_drops_its_files() {
        let (logs, _guard) = Logs::capture();
        let replacement = Skill::new("triage", "Sort bugs again.", "").unwrap();
        let mcp = FastMCP::new("s").skills([triage(), replacement]);
        let client = connect(&mcp).await;

        let (entry, old_file) = (
            client.get_skill("skill://triage/SKILL.md").await.unwrap(),
            client.read_resource("skill://triage/logo.png").await,
        );

        assert_eq!(
            (
                entry.frontmatter.description.as_str(),
                old_file.is_err(),
                logs.messages().first().map(String::as_str)
            ),
            (
                "Sort bugs again.",
                true,
                Some("replacing a skill registered earlier")
            )
        );
        client.close().await.unwrap();
    }
}
