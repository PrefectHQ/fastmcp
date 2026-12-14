//! Agent Skills, served under the MCP skills extension.
//!
//! A [`Skill`] is a `SKILL.md` and the files beside it.  A server serves
//! each file at `skill://<name>/<path>`, a `skill://<name>/_manifest`
//! listing, and `skills/list` and `skills/get` entries with each file's size
//! and SHA-256 digest.  The validation rules, URIs, and digests match the
//! Python port, so skills move between the ports byte for byte.

mod catalog;
mod directory;
mod error;
#[cfg(test)]
mod fixtures;
mod frontmatter;
mod provider;
mod scan;
pub(crate) mod serve;
mod source;
pub mod vendor;
pub(crate) mod wire;

use std::{collections::BTreeMap, sync::Arc};

use serde_json::Value;

pub(crate) use catalog::Catalog;
pub use error::SkillError;
pub use provider::{SkillsDirectoryProvider, SkillsDirectoryProviderBuilder};
pub(crate) use serve::{Registry, request_catalog};
pub(crate) use source::Skills;
pub use source::{LoadError, SkillCatalogProvider, SkillSource};

use crate::protocol::{self, JsonObject};

pub(crate) type RequestCatalog = tokio::sync::OnceCell<Box<Catalog>>;

/// The most files and bytes one skill may have, as in the Python port.
#[derive(Clone, Copy, Debug)]
pub(crate) struct Limits {
    pub(crate) files: usize,
    pub(crate) bytes: u64,
}

impl Limits {
    pub(crate) const DEFAULT: Limits = Limits {
        files: 512,
        bytes: 16 * 1024 * 1024,
    };

    pub(crate) fn check(self, files: usize, bytes: u64) -> Result<(), SkillError> {
        if files > self.files {
            return Err(SkillError::new(format!(
                "a skill may contain at most {} files",
                self.files
            )));
        }
        if bytes > self.bytes {
            return Err(SkillError::new(format!(
                "a skill may contain at most {} bytes",
                self.bytes
            )));
        }
        Ok(())
    }
}

/// An agent skill: a `SKILL.md` with YAML frontmatter, and supporting files.
/// A `Skill` holds the exact bytes of each file and never changes after it
/// is built.  A clone shares the files with the skill it came from.
#[derive(Clone, Debug, PartialEq)]
pub struct Skill {
    inner: Arc<Content>,
}

#[derive(Clone, Debug, PartialEq)]
struct Content {
    frontmatter: JsonObject,
    files: BTreeMap<String, Vec<u8>>,
}

impl Skill {
    /// A skill named `name` whose `SKILL.md` has this description in its
    /// frontmatter and `instructions` as its body.
    ///
    /// # Errors
    ///
    /// Returns an error when the name or description breaks the Agent Skills
    /// rules: a name of 1 to 64 lowercase letters, digits, and single
    /// hyphens, and a description of 1 to 1,024 characters.
    pub fn new(
        name: impl Into<String>,
        description: impl Into<String>,
        instructions: impl AsRef<str>,
    ) -> Result<Skill, SkillError> {
        let mut frontmatter = JsonObject::new();
        frontmatter.insert("name".to_owned(), Value::String(name.into()));
        frontmatter.insert("description".to_owned(), Value::String(description.into()));
        frontmatter::validate(&frontmatter)?;
        let skill_md = wire::render_skill_md(&frontmatter, instructions.as_ref());
        Skill::from_files([("SKILL.md", skill_md)])
    }

    /// The skill with one more file at `path`, a relative POSIX path.
    ///
    /// # Errors
    ///
    /// Returns an error when the path is not valid, is `SKILL.md`, or would
    /// take the skill past 512 files or 16 MiB.
    pub fn file(
        self,
        path: impl Into<String>,
        content: impl Into<Vec<u8>>,
    ) -> Result<Skill, SkillError> {
        let path = path.into();
        if path == "SKILL.md" {
            return Err(SkillError::new("pass SKILL.md content as instructions"));
        }
        let mut files = Arc::unwrap_or_clone(self.inner).files;
        files.insert(path, content.into());
        Skill::build(files, Limits::DEFAULT)
    }

    /// A skill from relative paths mapped to contents.  The files must
    /// include a `SKILL.md` that begins with valid frontmatter.
    ///
    /// # Errors
    ///
    /// Returns an error when a path is not a relative POSIX path, `SKILL.md`
    /// is missing or invalid, a file is also used as a directory, or the
    /// skill has more than 512 files or 16 MiB.
    pub fn from_files<P, C>(files: impl IntoIterator<Item = (P, C)>) -> Result<Skill, SkillError>
    where
        P: Into<String>,
        C: Into<Vec<u8>>,
    {
        let files = files
            .into_iter()
            .map(|(p, c)| (p.into(), c.into()))
            .collect();
        Skill::build(files, Limits::DEFAULT)
    }

    /// Reads the skill in the directory at `path`, once.  The directory's
    /// name must equal the name in its `SKILL.md`.  Symbolic links and
    /// special files are errors, so a skill never reaches outside its
    /// directory.
    ///
    /// # Errors
    ///
    /// Returns an error when the directory cannot be read or the skill in it
    /// is not valid.
    pub fn from_directory(path: impl AsRef<std::path::Path>) -> Result<Skill, SkillError> {
        directory::read(path.as_ref(), Limits::DEFAULT)
    }

    /// Writes the skill to the new directory `parent/<name>`, which
    /// [`from_directory`](Self::from_directory) reads back, creating
    /// `parent` when it is missing.  Returns the directory it wrote.
    ///
    /// # Errors
    ///
    /// Returns an error when `parent/<name>` already exists, so a skill
    /// never overwrites another, or when a file cannot be written; the
    /// directory is then removed again.
    pub fn write_dir(
        &self,
        parent: impl AsRef<std::path::Path>,
    ) -> Result<std::path::PathBuf, SkillError> {
        directory::write(self, parent.as_ref())
    }

    pub(crate) fn build(
        files: BTreeMap<String, Vec<u8>>,
        limits: Limits,
    ) -> Result<Skill, SkillError> {
        validate_files(&files, limits)?;
        let frontmatter = frontmatter::parse(&files["SKILL.md"])?;
        Ok(Skill {
            inner: Arc::new(Content { frontmatter, files }),
        })
    }

    /// The name in the skill's frontmatter.
    pub fn name(&self) -> &str {
        self.inner.frontmatter["name"].as_str().unwrap_or_default()
    }

    /// The description in the skill's frontmatter.
    pub fn description(&self) -> &str {
        self.inner.frontmatter["description"]
            .as_str()
            .unwrap_or_default()
    }

    /// The skill's frontmatter, as JSON.
    pub fn frontmatter(&self) -> &JsonObject {
        &self.inner.frontmatter
    }

    /// Every file of the skill, `SKILL.md` included, by relative path in
    /// sorted order.
    pub fn files(&self) -> &BTreeMap<String, Vec<u8>> {
        &self.inner.files
    }

    /// The `skills/list` and `skills/get` entry for the skill served at
    /// `path`, which is the skill's name unless a provider serves it below
    /// other folders.
    pub(crate) fn entry_at(&self, path: &str) -> protocol::Skill {
        let resources = self
            .files()
            .iter()
            .map(|(file, content)| {
                protocol::SkillResource::from_bytes(wire::file_uri(path, file), content)
            })
            .collect();
        let mut extra = self.frontmatter().clone();
        extra.remove("name");
        extra.remove("description");
        let mut frontmatter = protocol::SkillFrontmatter::new(self.name(), self.description());
        frontmatter.extra = extra;
        protocol::Skill::new(
            wire::file_uri(path, "SKILL.md"),
            frontmatter,
            protocol::SkillResources::Files(resources),
        )
    }
}

/// The Python port's file rules: relative POSIX paths with no empty, `.`, or
/// `..` segment, a `SKILL.md`, the limits, and no file that is also a
/// directory.
fn validate_files(files: &BTreeMap<String, Vec<u8>>, limits: Limits) -> Result<(), SkillError> {
    files.keys().try_for_each(|path| validate_path(path))?;
    if !files.contains_key("SKILL.md") {
        return Err(SkillError::new("a skill must contain SKILL.md"));
    }
    if files.contains_key("_manifest") {
        return Err(SkillError::new(
            "a skill cannot contain a file named _manifest, which the server serves as the file listing",
        ));
    }
    let bytes = files.values().map(|content| content.len() as u64).sum();
    limits.check(files.len(), bytes)?;
    match files.keys().find(|path| {
        path.match_indices('/')
            .any(|(index, _)| files.contains_key(&path[..index]))
    }) {
        Some(path) => Err(SkillError::new(format!(
            "skill file is also used as a directory: {path:?}"
        ))),
        None => Ok(()),
    }
}

/// Python's `_validate_relative_path`.  A second character of `:` is a
/// Windows drive to Python's `PureWindowsPath`.
pub(crate) fn validate_path(path: &str) -> Result<(), SkillError> {
    if path.is_empty() {
        return Err(SkillError::new(
            "skill file paths must be non-empty strings",
        ));
    }
    let drive = path.chars().nth(1) == Some(':');
    if path.starts_with('/') || drive || path.contains(['\\', '\0']) {
        return Err(SkillError::new(format!(
            "skill file path must be relative POSIX: {path:?}"
        )));
    }
    if path.split('/').any(|part| matches!(part, "" | "." | "..")) {
        return Err(SkillError::new(format!(
            "skill file path contains an invalid segment: {path:?}"
        )));
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use std::collections::BTreeMap;

    use rstest::rstest;
    use serde_json::json;

    use super::{Limits, Skill, SkillError};

    const SKILL_MD: &str = "---\nname: triage\ndescription: Sort bugs.\n---\nBody\n";

    fn files(extra: &[(&str, &str)]) -> BTreeMap<String, Vec<u8>> {
        [("SKILL.md", SKILL_MD)]
            .iter()
            .chain(extra)
            .map(|(path, content)| ((*path).to_owned(), content.as_bytes().to_vec()))
            .collect()
    }

    #[test]
    fn write_dir_writes_a_skill_that_from_directory_reads_back() {
        let temp = tempfile::TempDir::new().unwrap();
        let skill = Skill::from_files(files(&[("ref/a.md", "A")])).unwrap();

        let root = skill.write_dir(temp.path()).unwrap();

        assert_eq!(Skill::from_directory(root).unwrap(), skill);
    }

    #[test]
    fn new_writes_the_skill_md() {
        let skill = Skill::new(
            "issue-triage",
            "Assign a bug: to a team.",
            "Check for duplicates.\n",
        )
        .unwrap();

        assert_eq!(
            (
                String::from_utf8(skill.files()["SKILL.md"].clone()).unwrap(),
                skill.name(),
                skill.description()
            ),
            (
                "---\nname: issue-triage\ndescription: \"Assign a bug: to a team.\"\n---\nCheck for duplicates.\n".to_owned(),
                "issue-triage",
                "Assign a bug: to a team."
            )
        );
    }

    #[test]
    fn new_rejects_an_invalid_name() {
        assert!(
            Skill::new("Bad Name", "d", "")
                .unwrap_err()
                .to_string()
                .starts_with("name must be")
        );
    }

    #[test]
    fn file_adds_a_file() {
        let skill = Skill::new("a", "d", "")
            .unwrap()
            .file("notes/a.md", "x")
            .unwrap();

        assert_eq!(
            skill.files().keys().collect::<Vec<_>>(),
            vec!["SKILL.md", "notes/a.md"]
        );
    }

    #[test]
    fn file_rejects_skill_md() {
        assert_eq!(
            Skill::new("a", "d", "").unwrap().file("SKILL.md", "x"),
            Err(SkillError::new("pass SKILL.md content as instructions"))
        );
    }

    #[test]
    fn from_files_reads_the_frontmatter() {
        let skill = Skill::from_files([("SKILL.md", SKILL_MD)]).unwrap();

        assert_eq!(
            serde_json::Value::Object(skill.frontmatter().clone()),
            json!({ "name": "triage", "description": "Sort bugs." })
        );
    }

    #[rstest]
    #[case::empty_path(files(&[("", "x")]), "skill file paths must be non-empty strings")]
    #[case::absolute(files(&[("/a", "x")]), "skill file path must be relative POSIX: \"/a\"")]
    #[case::drive(files(&[("c:a", "x")]), "skill file path must be relative POSIX: \"c:a\"")]
    #[case::backslash(files(&[("a\\b", "x")]), "skill file path must be relative POSIX: \"a\\\\b\"")]
    #[case::nul(files(&[("a\0", "x")]), "skill file path must be relative POSIX: \"a\\0\"")]
    #[case::dot(files(&[("./a", "x")]), "skill file path contains an invalid segment: \"./a\"")]
    #[case::dot_dot(files(&[("a/../b", "x")]), "skill file path contains an invalid segment: \"a/../b\"")]
    #[case::double_slash(files(&[("a//b", "x")]), "skill file path contains an invalid segment: \"a//b\"")]
    #[case::manifest_file(files(&[("_manifest", "x")]), "a skill cannot contain a file named _manifest, which the server serves as the file listing")]
    #[case::no_skill_md(BTreeMap::from([("a.md".to_owned(), vec![])]), "a skill must contain SKILL.md")]
    #[case::file_as_directory(files(&[("a", "x"), ("a/b", "y")]), "skill file is also used as a directory: \"a/b\"")]
    #[case::bad_frontmatter(BTreeMap::from([("SKILL.md".to_owned(), b"no".to_vec())]), "SKILL.md must begin with YAML frontmatter")]
    fn invalid_files_are_rejected(#[case] files: BTreeMap<String, Vec<u8>>, #[case] message: &str) {
        assert_eq!(
            Skill::build(files, Limits::DEFAULT),
            Err(SkillError::new(message))
        );
    }

    #[rstest]
    #[case::at_the_limits(Limits { files: 2, bytes: 1000 }, Ok(()))]
    #[case::too_many_files(Limits { files: 1, bytes: 1000 }, Err(SkillError::new("a skill may contain at most 1 files")))]
    #[case::too_many_bytes(Limits { files: 2, bytes: 10 }, Err(SkillError::new("a skill may contain at most 10 bytes")))]
    fn limits_are_checked(#[case] limits: Limits, #[case] expected: Result<(), SkillError>) {
        let result = Skill::build(files(&[("a", "x")]), limits).map(drop);

        assert_eq!(result, expected);
    }

    /// The expected error comes from the OS, because each OS words "not
    /// found" differently.
    #[test]
    fn from_directory_reports_a_missing_directory() {
        let missing = "/nonexistent/skill";

        assert_eq!(
            Skill::from_directory(missing),
            Err(SkillError::from(std::fs::metadata(missing).unwrap_err()))
        );
    }

    #[test]
    fn the_default_limits_match_python() {
        assert_eq!(
            (Limits::DEFAULT.files, Limits::DEFAULT.bytes),
            (512, 16 * 1024 * 1024)
        );
    }
}
