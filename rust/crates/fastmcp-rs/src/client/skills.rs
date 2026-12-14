//! Listing and reading skills from a server.

use std::collections::{BTreeMap, HashSet};

use base64::{Engine, engine::general_purpose::STANDARD};
use rmcp::model::{
    GetSkillRequestParams, PaginatedRequestParams, ReadResourceDirectoryRequestParams,
};
use serde_json::Value;
use tracing::Instrument as _;

use super::{Client, ClientError};
use crate::{
    protocol::{self, ResourceContents, SkillResources},
    skills::{Limits, Skill, SkillError},
};

impl Client {
    /// Every skill the server serves, following `skills/list` from page to
    /// page.
    ///
    /// # Errors
    ///
    /// Returns [`ClientError::Skill`] when the server sends the same cursor
    /// twice, which would page forever, and the server's protocol error
    /// otherwise, including method-not-found when the server does not
    /// advertise the skills extension.
    pub async fn list_skills(&self) -> Result<Vec<protocol::Skill>, ClientError> {
        let service = self.connection().service();
        let mut skills = Vec::new();
        let mut seen = HashSet::new();
        let mut cursor = None;
        loop {
            let span = self.connection.span("skills/list", "");
            let mut params = PaginatedRequestParams::default().with_cursor(cursor);
            params.meta = self.connection.traced_meta("skills/list", &span);
            let params = (params.cursor.is_some() || params.meta.is_some()).then_some(params);
            let list = self.connection.request(service.list_skills(params));
            let page = span.finish(list.instrument(span.span()).await)?;
            skills.extend(page.skills);
            let Some(next) = page.next_cursor else {
                return Ok(skills);
            };
            if !seen.insert(next.clone()) {
                return Err(
                    SkillError::new(format!("skills/list sent the cursor {next:?} twice")).into(),
                );
            }
            cursor = Some(next);
        }
    }

    /// The direct children of the directory at `uri`, such as
    /// `skill://review/references`, following `resources/directory/read`
    /// from page to page.  A child is a file or a directory, whose MIME
    /// type is `inode/directory`.
    ///
    /// # Errors
    ///
    /// Returns [`ClientError::Skill`] when the server sends the same cursor
    /// twice, and the server's protocol error otherwise, which is
    /// invalid-params for a URI that is not a directory it serves.
    pub async fn read_directory(&self, uri: &str) -> Result<Vec<protocol::Resource>, ClientError> {
        let service = self.connection().service();
        let mut children = Vec::new();
        let mut seen = HashSet::new();
        let mut cursor = None;
        loop {
            let mut params = ReadResourceDirectoryRequestParams::new(uri);
            params.cursor = cursor;
            let page = self
                .connection
                .request(service.read_resource_directory(params))
                .await?;
            children.extend(page.resources);
            let Some(next) = page.next_cursor else {
                return Ok(children);
            };
            if !seen.insert(next.clone()) {
                return Err(SkillError::new(format!(
                    "resources/directory/read sent the cursor {next:?} twice"
                ))
                .into());
            }
            cursor = Some(next);
        }
    }

    /// The `skills/get` entry of the skill whose `SKILL.md` is at `uri`.
    ///
    /// # Errors
    ///
    /// Returns the server's protocol error, which is invalid-params for a
    /// URI it does not serve.
    pub async fn get_skill(&self, uri: &str) -> Result<protocol::Skill, ClientError> {
        let span = self.connection.span("skills/get", uri);
        let mut params = GetSkillRequestParams::new(uri);
        params.meta = self.connection.traced_meta("skills/get", &span);
        let get = self
            .connection
            .request(self.connection.service().get_skill(params));
        Ok(span.finish(get.instrument(span.span()).await)?.skill)
    }

    /// Reads every file of the skill whose `SKILL.md` is at `uri`, checks
    /// each against the size and digest `skills/get` promised, and returns
    /// the skill.
    ///
    /// # Errors
    ///
    /// Returns [`ClientError::Skill`] when the entry is for another URI,
    /// lists more than 512 files or 16 MiB, or a file outside the skill;
    /// when a file does not match its size or digest; or when the files do
    /// not make a valid skill with the entry's frontmatter.
    pub async fn read_skill(&self, uri: &str) -> Result<Skill, ClientError> {
        let entry = self.get_skill(uri).await?;
        let files = checked_files(uri, &entry, Limits::DEFAULT)?;
        let mut contents = BTreeMap::new();
        for (path, resource) in files {
            let content = self.read_skill_file(&resource.uri).await?;
            resource.verify(&content).map_err(SkillError::from)?;
            contents.insert(path, content);
        }
        let skill = Skill::from_files(contents)?;
        matching(skill, &entry)
    }

    async fn read_skill_file(&self, uri: &str) -> Result<Vec<u8>, ClientError> {
        let result = self.read_resource(uri).await?;
        Ok(file_bytes(uri, result.contents)?)
    }
}

/// The entry's files by path within the skill, once the entry is checked
/// against the URI it was asked for and the limits, before any file is
/// read.
pub(crate) fn checked_files<'a>(
    uri: &str,
    entry: &'a protocol::Skill,
    limits: Limits,
) -> Result<Vec<(String, &'a protocol::SkillResource)>, SkillError> {
    if entry.uri != uri {
        return Err(SkillError::new(format!(
            "skills/get for {uri} returned the skill at {}",
            entry.uri
        )));
    }
    let SkillResources::Files(files) = &entry.resources else {
        return Err(SkillError::new(format!(
            "{uri} is a dynamic skill, which cannot be read whole"
        )));
    };
    // The sizes come from the server, so a sum that overflows is over the
    // limit rather than a panic or a wrapped total that passes.
    let bytes = files
        .iter()
        .try_fold(0u64, |sum, file| sum.checked_add(file.size));
    limits.check(files.len(), bytes.unwrap_or(u64::MAX))?;
    let prefix = uri.strip_suffix("SKILL.md").unwrap_or(uri);
    let mut paths = HashSet::new();
    files
        .iter()
        .map(|file| {
            let path = file.uri.strip_prefix(prefix);
            match path.and_then(crate::skills::wire::unquote) {
                Some(path) if paths.insert(path.clone()) => Ok((path, file)),
                Some(path) => Err(SkillError::new(format!(
                    "{uri} lists the file {path:?} twice"
                ))),
                None => Err(SkillError::new(format!(
                    "{} is not a file of the skill {uri}",
                    file.uri
                ))),
            }
        })
        .collect()
}

/// The bytes of a skill file, which a server sends as one text or blob.
/// The contents are read through their JSON form, because rmcp may add
/// kinds of contents and a match would need an arm no server reaches.
pub(crate) fn file_bytes(
    uri: &str,
    contents: Vec<ResourceContents>,
) -> Result<Vec<u8>, SkillError> {
    let [content] = <[ResourceContents; 1]>::try_from(contents).map_err(|contents| {
        SkillError::new(format!(
            "{uri} has {} contents; a skill file has 1",
            contents.len()
        ))
    })?;
    let value = serde_json::to_value(content).unwrap_or_default();
    let field = |name: &str| value.get(name).and_then(Value::as_str).map(str::to_owned);
    match (field("text"), field("blob")) {
        (Some(text), _) => Ok(text.into_bytes()),
        (None, blob) => STANDARD
            .decode(blob.unwrap_or_default())
            .map_err(|error| SkillError::new(format!("{uri} is not valid base64: {error}"))),
    }
}

/// The skill, when its frontmatter is the one the entry listed.
pub(crate) fn matching(skill: Skill, entry: &protocol::Skill) -> Result<Skill, ClientError> {
    let listed = serde_json::to_value(&entry.frontmatter)?;
    if Value::Object(skill.frontmatter().clone()) != listed {
        return Err(SkillError::new(format!(
            "the skill at {} does not match its entry's frontmatter",
            entry.uri
        ))
        .into());
    }
    Ok(skill)
}

#[cfg(test)]
mod tests {
    use std::borrow::Cow;

    use super::{checked_files, file_bytes, matching};
    use crate::{
        FastMCP,
        client::{Client, ConnectOptions, Connection},
        protocol::{
            JsonObject, ResourceContents, Skill as Entry, SkillFrontmatter, SkillResource,
            SkillResources,
        },
        skills::{Limits, Skill, SkillError},
    };
    use rmcp::{
        ErrorData, RoleServer, ServerHandler, ServiceExt,
        model::{
            ListSkillsResult, PaginatedRequestParams, ProtocolVersion, ResourcesCapability,
            SKILLS_EXTENSION_ID, ServerCapabilities, ServerConfig,
        },
        service::RequestContext,
    };
    use rstest::rstest;

    fn skill(name: &str) -> Skill {
        Skill::new(name, "Sort bugs.", "Body\n")
            .unwrap()
            .file("my notes/a+b.md", "\u{feff}line one\r\nline two\r\n")
            .unwrap()
            .file("logo.png", vec![0x89, b'P', b'N', b'G', 0, 0xff])
            .unwrap()
    }

    #[tokio::test]
    async fn list_skills_follows_every_page() {
        let mcp = FastMCP::new("s")
            .list_page_size(1)
            .skills([skill("a"), skill("b"), skill("c")]);
        let client = Client::connect(&mcp).await.unwrap();

        let skills = client.list_skills().await.unwrap();

        assert_eq!(
            skills.iter().map(|s| s.uri.as_str()).collect::<Vec<_>>(),
            vec![
                "skill://a/SKILL.md",
                "skill://b/SKILL.md",
                "skill://c/SKILL.md"
            ]
        );
        client.close().await.unwrap();
    }

    /// A server that sends the same cursor on every page.
    fn directory_read() -> JsonObject {
        JsonObject::from_iter([("directoryRead".to_owned(), true.into())])
    }

    #[derive(Clone)]
    struct RepeatingCursor;

    impl ServerHandler for RepeatingCursor {
        fn get_info(&self) -> ServerConfig {
            let mut capabilities = ServerCapabilities::default();
            capabilities.resources = Some(ResourcesCapability::default());
            capabilities.extensions =
                Some([(SKILLS_EXTENSION_ID.to_owned(), directory_read())].into());
            ServerConfig::new(capabilities).with_protocol_version(ProtocolVersion::V_2026_07_28)
        }

        fn supported_protocol_versions(&self) -> Cow<'static, [ProtocolVersion]> {
            Cow::Borrowed(&[ProtocolVersion::V_2026_07_28])
        }

        fn list_skills(
            &self,
            _: Option<PaginatedRequestParams>,
            _: RequestContext<RoleServer>,
        ) -> impl Future<Output = Result<ListSkillsResult, ErrorData>> + Send + '_ {
            let mut result = ListSkillsResult::with_all_items(Vec::new());
            result.next_cursor = Some("again".to_owned());
            std::future::ready(Ok(result))
        }

        fn read_resource_directory(
            &self,
            _: rmcp::model::ReadResourceDirectoryRequestParams,
            _: RequestContext<RoleServer>,
        ) -> impl Future<Output = Result<rmcp::model::ReadResourceDirectoryResult, ErrorData>> + Send + '_
        {
            let mut result = rmcp::model::ReadResourceDirectoryResult::with_all_items(Vec::new());
            result.next_cursor = Some("again".to_owned());
            std::future::ready(Ok(result))
        }
    }

    #[tokio::test]
    async fn read_directory_fails_when_a_cursor_repeats() {
        let (server_io, client_io) = tokio::io::duplex(4096);
        tokio::spawn(async move {
            RepeatingCursor
                .serve(server_io)
                .await
                .unwrap()
                .waiting()
                .await
        });
        let connection = Connection::over(client_io, ConnectOptions::default())
            .await
            .unwrap();
        let client = Client { connection };

        let error = client.read_directory("skill://a").await.unwrap_err();

        assert_eq!(
            error.to_string(),
            "resources/directory/read sent the cursor \"again\" twice"
        );
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn list_skills_fails_when_a_cursor_repeats() {
        let (server_io, client_io) = tokio::io::duplex(4096);
        tokio::spawn(async move {
            RepeatingCursor
                .serve(server_io)
                .await
                .unwrap()
                .waiting()
                .await
        });
        let connection = Connection::over(client_io, ConnectOptions::default())
            .await
            .unwrap();
        let client = Client { connection };

        let error = client.list_skills().await.unwrap_err();

        assert_eq!(
            error.to_string(),
            "skills/list sent the cursor \"again\" twice"
        );
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn list_skills_needs_the_extension() {
        let client = Client::connect(&FastMCP::new("s")).await.unwrap();

        let error = client.list_skills().await.unwrap_err();

        assert!(error.to_string().contains("-32601"));
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn read_skill_round_trips_every_byte() {
        let client = Client::connect(&FastMCP::new("s").skill(skill("my-skill")))
            .await
            .unwrap();

        let read = client
            .read_skill("skill://my-skill/SKILL.md")
            .await
            .unwrap();

        assert_eq!(read, skill("my-skill"));
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn get_skill_of_an_unknown_uri_is_invalid_params() {
        let client = Client::connect(&FastMCP::new("s").skill(skill("a")))
            .await
            .unwrap();

        let error = client.read_skill("skill://b/SKILL.md").await.unwrap_err();

        assert_eq!(
            error.to_string(),
            "unknown skill: skill://b/SKILL.md (-32602)"
        );
        client.close().await.unwrap();
    }

    fn entry(uri: &str, resources: SkillResources) -> Entry {
        Entry::new(uri, SkillFrontmatter::new("a", "d"), resources)
    }

    fn file(uri: &str, size: u64) -> SkillResource {
        SkillResource::new(uri, "sha256:0", size)
    }

    #[rstest]
    #[case::other_uri(entry("skill://b/SKILL.md", SkillResources::Files(vec![])), Limits::DEFAULT, "skills/get for skill://a/SKILL.md returned the skill at skill://b/SKILL.md")]
    #[case::dynamic(
        entry("skill://a/SKILL.md", SkillResources::Dynamic),
        Limits::DEFAULT,
        "skill://a/SKILL.md is a dynamic skill, which cannot be read whole"
    )]
    #[case::too_many_files(entry("skill://a/SKILL.md", SkillResources::Files(vec![file("skill://a/SKILL.md", 1), file("skill://a/b", 1)])), Limits { files: 1, bytes: 10 }, "a skill may contain at most 1 files")]
    #[case::too_many_bytes(entry("skill://a/SKILL.md", SkillResources::Files(vec![file("skill://a/SKILL.md", 11)])), Limits { files: 1, bytes: 10 }, "a skill may contain at most 10 bytes")]
    #[case::outside(entry("skill://a/SKILL.md", SkillResources::Files(vec![file("skill://b/x", 1)])), Limits::DEFAULT, "skill://b/x is not a file of the skill skill://a/SKILL.md")]
    #[case::overflowing_sizes(entry("skill://a/SKILL.md", SkillResources::Files(vec![file("skill://a/SKILL.md", u64::MAX), file("skill://a/b", 2)])), Limits::DEFAULT, "a skill may contain at most 16777216 bytes")]
    #[case::not_utf8(entry("skill://a/SKILL.md", SkillResources::Files(vec![file("skill://a/%FF", 1)])), Limits::DEFAULT, "skill://a/%FF is not a file of the skill skill://a/SKILL.md")]
    #[case::same_path_twice(entry("skill://a/SKILL.md", SkillResources::Files(vec![file("skill://a/x%2By", 1), file("skill://a/x%2by", 1)])), Limits::DEFAULT, "skill://a/SKILL.md lists the file \"x+y\" twice")]
    fn entries_are_checked_before_reading(
        #[case] entry: Entry,
        #[case] limits: Limits,
        #[case] message: &str,
    ) {
        let error = checked_files("skill://a/SKILL.md", &entry, limits).unwrap_err();

        assert_eq!(error, SkillError::new(message));
    }

    #[test]
    fn file_paths_are_decoded() {
        let entry = entry(
            "skill://a/SKILL.md",
            SkillResources::Files(vec![file("skill://a/my%20notes/a%2Bb.md", 1)]),
        );

        let files = checked_files("skill://a/SKILL.md", &entry, Limits::DEFAULT).unwrap();

        assert_eq!(files[0].0, "my notes/a+b.md");
    }

    #[rstest]
    #[case::text(vec![ResourceContents::text("hi", "u")], Ok(b"hi".to_vec()))]
    #[case::blob(vec![ResourceContents::blob("/w==", "u")], Ok(vec![0xff]))]
    #[case::not_base64(vec![ResourceContents::blob("%", "u")], Err(SkillError::new("u is not valid base64: Invalid symbol 37, offset 0.")))]
    #[case::two(vec![ResourceContents::text("a", "u"), ResourceContents::text("b", "u")], Err(SkillError::new("u has 2 contents; a skill file has 1")))]
    fn file_bytes_come_from_one_text_or_blob(
        #[case] contents: Vec<ResourceContents>,
        #[case] expected: Result<Vec<u8>, SkillError>,
    ) {
        assert_eq!(file_bytes("u", contents), expected);
    }

    #[test]
    fn a_skill_must_match_its_entry_frontmatter() {
        let listed = entry("skill://a/SKILL.md", SkillResources::Files(vec![]));

        let error = matching(Skill::new("a", "other", "").unwrap(), &listed).unwrap_err();

        assert_eq!(
            error.to_string(),
            "the skill at skill://a/SKILL.md does not match its entry's frontmatter"
        );
    }

    #[rstest]
    #[case::size(b"tampered".as_slice(), "skill://a/x is 8 bytes, the manifest says 1")]
    #[case::digest(b"y".as_slice(), "skill://a/x has digest sha256:a1fce4363854ff888cff4b8e7875d600c2682390412a8cf79b37d0b11148b0fa, the manifest says sha256:2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881")]
    fn a_file_must_match_its_size_and_digest(#[case] content: &[u8], #[case] message: &str) {
        let resource = SkillResource::from_bytes("skill://a/x", b"x");

        let error = SkillError::from(resource.verify(content).unwrap_err());

        assert_eq!(error.to_string(), message);
    }
}
