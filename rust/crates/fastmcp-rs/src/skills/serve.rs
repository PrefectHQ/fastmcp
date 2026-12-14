//! Serving skills over `skills/list`, `skills/get`,
//! `resources/directory/read`, and `skill://` resources.
//!
//! The skills extension advertises the capability and serves the three
//! methods.  The files are resources, which the resources module serves
//! from the same [`Catalog`].

use std::sync::Arc;

use rmcp::model::ReadResourceDirectoryRequestParams;

use super::{
    Skill,
    catalog::{Catalog, Reported},
    source::{SkillSource, Source},
};
use crate::{
    Context, FastMCP, ProtocolError, ServerHandle,
    extension::{Method, ServerExtension},
    protocol::{
        self, GetSkillRequestParams, JsonObject, PaginatedRequestParams, SKILLS_EXTENSION_ID,
    },
    server::{
        changes::Changed,
        pagination::{hinted, hints, page, paged},
    },
};

impl FastMCP {
    /// Serves a skill at `skill://<name>/`.  A skill with the same name
    /// replaces the earlier one, files and all.  The first skill or
    /// [source](Self::skill_source) registers the skills extension, so
    /// serving fails with
    /// [`Error::InvalidExtension`](crate::Error::InvalidExtension) when
    /// another extension has its identifier.
    #[must_use]
    pub fn skill(self, skill: Skill) -> Self {
        self.add_skill_component(|skills| skills.add(skill))
    }

    /// Serves skills.
    #[must_use]
    pub fn skills(self, skills: impl IntoIterator<Item = Skill>) -> Self {
        skills.into_iter().fold(self, Self::skill)
    }

    /// Serves the skills of a [`SkillSource`], such as a
    /// [`SkillsDirectoryProvider`](super::SkillsDirectoryProvider) or a
    /// [`SkillCatalogProvider`](super::SkillCatalogProvider), as
    /// [`skill`](Self::skill) serves one.  Each skill is served at the path
    /// its source keys it by.
    ///
    /// The server's own skills come first, then each source's in the order
    /// added.  The first skill at a path wins, as a whole: the files only
    /// a later source has at that path are not listed, not in a directory,
    /// and not readable.
    #[must_use]
    pub fn skill_source(self, source: impl SkillSource) -> Self {
        let source = Source(Arc::new(source));
        self.add_skill_component(|skills| skills.add_source(source))
    }

    fn add_skill_component(self, add: impl FnOnce(&mut Registry)) -> Self {
        self.handle().add_skill_component(add);
        self
    }
}

impl ServerHandle {
    /// Serves the skills of `source` after the server's own, as
    /// [`FastMCP::skill_source`] does.
    pub(crate) fn add_skill_source(&self, source: impl SkillSource) {
        let source = Source(Arc::new(source));
        self.add_skill_component(|skills| skills.add_source(source));
    }

    /// Changes the server's skills with `add`, and registers the skills
    /// extension with the first skill or source.
    fn add_skill_component(&self, add: impl FnOnce(&mut Registry)) {
        let first = self.update(Changed::RESOURCES, |components| {
            let first = components.skills.is_empty();
            if first {
                components.skills.providers_before = components.providers.list().len();
            }
            add(&mut components.skills);
            first
        });
        if first {
            self.add_extension(Arc::new(SkillsExtension), false);
        }
    }
}

/// The skills extension (SEP-2640): `skills/list`, `skills/get`, and
/// `resources/directory/read` over the server's skills.
struct SkillsExtension;

impl ServerExtension for SkillsExtension {
    fn identifier(&self) -> &str {
        SKILLS_EXTENSION_ID
    }

    /// The extension serves `resources/directory/read` for every directory
    /// in the skill namespace.
    fn settings(&self) -> JsonObject {
        JsonObject::from_iter([("directoryRead".to_owned(), true.into())])
    }

    fn methods(&self) -> Vec<Method> {
        vec![
            Method::new("skills/list", list),
            Method::new("skills/get", get),
            Method::new("resources/directory/read", read_directory),
        ]
    }
}

/// One page of the skills, sorted by URI.
async fn list(
    ctx: Context,
    request: Option<PaginatedRequestParams>,
) -> Result<protocol::ListSkillsResult, ProtocolError> {
    let catalog = request_catalog(&ctx).await.readable(&ctx).await;
    let components = ctx.server().read();
    let cursor = request.as_ref().and_then(|r| r.cursor.as_deref());
    paged!(
        protocol::ListSkillsResult,
        page(
            catalog.entries(),
            |skill| &skill.uri,
            cursor,
            &components.options
        )
    )
}

/// The entry of the skill at the request's URI.
async fn get(
    ctx: Context,
    request: GetSkillRequestParams,
) -> Result<protocol::GetSkillResult, ProtocolError> {
    let catalog = request_catalog(&ctx).await.readable(&ctx).await;
    let entry = catalog.entry(&request.uri).ok_or_else(|| {
        catalog.failure(&ctx).unwrap_or_else(|| {
            ProtocolError::invalid_params(format!("unknown skill: {}", request.uri))
        })
    });
    let hints = hints(&ctx.server().read().options);
    hinted!(entry.map(protocol::GetSkillResult::new), hints)
}

/// One page of the direct children of a directory in the skill namespace,
/// in URI order.
async fn read_directory(
    ctx: Context,
    request: ReadResourceDirectoryRequestParams,
) -> Result<protocol::ListResourcesResult, ProtocolError> {
    let catalog = request_catalog(&ctx).await.readable(&ctx).await;
    let children = catalog.read_directory(&request.uri, &ctx)?;
    let components = ctx.server().read();
    paged!(
        protocol::ListResourcesResult,
        page(
            children,
            |resource| &resource.uri,
            request.cursor.as_deref(),
            &components.options
        )
    )
}

/// The file at `uri` of one of the server's own skills, which every
/// request sees; a source's skills load for a request, so they are not
/// here.
pub(crate) fn own_file(server: &ServerHandle, uri: &str) -> Option<protocol::Resource> {
    let skills = server.read().skills.skills.clone();
    let resources = Catalog::of(&skills).resources();
    resources.into_iter().find(|resource| resource.uri == uri)
}

/// Access checks, the pages of a mounted list and the files behind its
/// entries must agree even when a source changes between calls.
pub(crate) async fn request_catalog(ctx: &Context) -> &Catalog {
    if let Some(local) = &ctx.source_catalog {
        return local;
    }
    ctx.skill_catalog()
        .get_or_init(|| async {
            let snapshot = ctx.server().read().skills.clone();
            Box::new(
                Catalog::build(&snapshot.skills, &snapshot.sources, ctx, &snapshot.reported).await,
            )
        })
        .await
}

/// The skills a server serves.  A skill replaces an earlier one of the
/// same name, taking its place, as a key of a Python dict does.
#[derive(Clone, Debug, Default)]
pub(crate) struct Registry {
    skills: Vec<Skill>,
    sources: Vec<Source>,
    reported: Arc<Reported>,
    /// How many providers the server had when its first skill or source
    /// was added.  The skills' resources are listed after that many
    /// providers' and before the rest, as Python lists them: a skills
    /// provider and the mounts sit in the order they were added.
    providers_before: usize,
}

impl Registry {
    pub(crate) fn providers_before(&self) -> usize {
        self.providers_before
    }

    pub(crate) fn add(&mut self, skill: Skill) {
        if let Some(index) = self.skills.iter().position(|s| s.name() == skill.name()) {
            tracing::warn!(skill = skill.name(), "replacing a skill registered earlier");
            self.skills[index] = skill;
            return;
        }
        self.skills.push(skill);
    }

    pub(crate) fn add_source(&mut self, source: Source) {
        self.sources.push(source);
    }

    pub(crate) fn is_empty(&self) -> bool {
        self.skills.is_empty() && self.sources.is_empty()
    }

    /// Whether one of the server's own skills serves `uri`.  A source's
    /// skills are known only when a request loads them.
    pub(crate) fn serves(&self, uri: &str) -> bool {
        let own = Catalog::of(&self.skills);
        own.serves(uri)
    }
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
