//! Resources read from the file system: [`Resource::file`] and
//! [`Resource::directory`], after the Python library's `FileResource` and
//! `DirectoryResource`.

use std::{
    fs, io,
    path::{Path, PathBuf},
    sync::Arc,
};

use regex::Regex;

use super::{Params, Resource, ResourceContent, ResourceError, ResourceResult};
use crate::Context;

/// Why [`Resource::file`] or [`Resource::directory`] cannot make a
/// resource.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
#[non_exhaustive]
pub enum FileResourceError {
    /// The path is relative, so what it names would depend on the
    /// directory the server started in.
    #[error("path {} must be absolute", .0.display())]
    RelativePath(PathBuf),
    /// The pattern of a [`DirectoryListing`] is not a glob pattern.
    #[error("pattern {pattern:?} is not a valid glob pattern")]
    InvalidPattern {
        /// The pattern.
        pattern: String,
    },
}

impl Resource {
    /// A resource at `uri` whose contents are the file at `path`, read on
    /// every read.
    ///
    /// The MIME type is `text/plain`, or
    /// [`UI_MIME_TYPE`](crate::apps::UI_MIME_TYPE) at a `ui://` URI, until
    /// [`Resource::mime_type`] names another.  A file whose MIME type is a
    /// text type is sent as text and any other as a blob.  A text type is
    /// one that starts with `text/`, or a JSON, XML, or JavaScript type, so
    /// `application/json` and any `+json` type are text; the Python library
    /// sends those as blobs.  A file that cannot be read, or a text file
    /// that is not UTF-8, fails the read with a message that names the file
    /// but not the cause, which the server logs.  The URI is never a
    /// template.
    ///
    /// # Errors
    ///
    /// Returns [`FileResourceError::RelativePath`] when `path` is not
    /// absolute.
    pub fn file(
        uri: impl Into<String>,
        path: impl Into<PathBuf>,
    ) -> Result<Resource, FileResourceError> {
        let path = Arc::new(absolute(path.into())?);
        let resource = Self::build(uri.into(), None, move |_: Context, _: Params| {
            read_file(Arc::clone(&path))
        });
        let mime_type = resource.mime_type.clone();
        Ok(resource.mime_type(mime_type.unwrap_or_else(|| "text/plain".to_owned())))
    }

    /// A resource at `uri` whose contents are the list of files in the
    /// directory at `path`, as JSON of the form
    /// `{"files": ["a.txt", "sub/b.txt"]}`.  Each name is relative to the
    /// directory and uses `/`, and the names are sorted.  Only files are
    /// listed, and a link to a file counts as a file.  The list is made on
    /// every read.
    ///
    /// The MIME type is `application/json` until [`Resource::mime_type`]
    /// names another.  A directory that is missing or cannot be read fails
    /// the read with a message that names it but not the cause, which the
    /// server logs; a subdirectory that cannot be read is left out.  The
    /// URI is never a template.
    ///
    /// # Errors
    ///
    /// Returns [`FileResourceError::RelativePath`] when `path` is not
    /// absolute, and [`FileResourceError::InvalidPattern`] when the
    /// listing's pattern is not a glob pattern.
    pub fn directory(
        uri: impl Into<String>,
        path: impl Into<PathBuf>,
        listing: DirectoryListing,
    ) -> Result<Resource, FileResourceError> {
        let path = Arc::new(absolute(path.into())?);
        let matcher = Arc::new(listing.matcher()?);
        let resource = Self::build(uri.into(), None, move |_: Context, _: Params| {
            read_directory(Arc::clone(&path), Arc::clone(&matcher))
        });
        Ok(resource.mime_type("application/json"))
    }
}

fn absolute(path: PathBuf) -> Result<PathBuf, FileResourceError> {
    if path.is_absolute() {
        return Ok(path);
    }
    Err(FileResourceError::RelativePath(path))
}

async fn read_file(path: Arc<PathBuf>) -> Result<ResourceResult, ResourceError> {
    let file = Arc::clone(&path);
    match crate::__private::spawn_blocking(move || fs::read(&*file)).await? {
        Ok(bytes) => Ok(ResourceResult::new([ResourceContent::file(
            bytes,
            path.to_path_buf(),
        )])),
        Err(error) => Err(unreadable("file", &path, &error)),
    }
}

async fn read_directory(
    path: Arc<PathBuf>,
    matcher: Arc<Matcher>,
) -> Result<ResourceResult, ResourceError> {
    let dir = Arc::clone(&path);
    let listed = crate::__private::spawn_blocking(move || matcher.list(&dir)).await?;
    match listed {
        Ok(files) => {
            let text = serde_json::to_string_pretty(&serde_json::json!({ "files": files }))?;
            Ok(ResourceResult::new([ResourceContent::text(text)]))
        }
        Err(error) => Err(unreadable("directory", &path, &error)),
    }
}

/// The error a client sees for a file or directory that cannot be read,
/// which names it as the Python library does, with the cause in the log.
fn unreadable(kind: &str, path: &Path, error: &io::Error) -> ResourceError {
    tracing::warn!(path = %path.display(), %error, "reading a {kind} resource failed");
    ResourceError::new(format!("Error reading {kind} {}", path.display()))
}

/// Which files [`Resource::directory`] lists.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct DirectoryListing {
    recursive: bool,
    pattern: Option<String>,
}

impl DirectoryListing {
    /// The files directly in the directory.
    pub fn new() -> Self {
        Self::default()
    }

    /// Lists the files in subdirectories too.  A link to a directory is
    /// not followed, here or by a pattern.
    #[must_use]
    pub fn recursive(mut self) -> Self {
        self.recursive = true;
        self
    }

    /// Keeps the files whose path below the directory matches `pattern`,
    /// by the rules of Python 3.14's `Path.glob`: `*` matches any run of
    /// characters but `/`, `?` one character but `/`, and `[abc]`,
    /// `[a-z]`, and `[!abc]` one character of a set.  A `**` that is a
    /// whole segment matches any number of directories, so `**/*.md`
    /// keeps the Markdown files at any depth, and a `**` at the end keeps
    /// every file below; a `**` within a segment is `*`.  So `*.md` keeps
    /// the Markdown files in the directory, and `docs/*.md` those in
    /// `docs`.  In a recursive listing a pattern matches the end of a
    /// path, so `*.md` keeps Markdown files at any depth, as Python's
    /// `rglob` does.  Without a pattern, every file is kept.
    ///
    /// A link to a directory is never followed, so its files are not
    /// listed, even when a pattern names it, such as `linked/*`.  Python's
    /// `glob` follows a link that a pattern names and not one that `**`
    /// reaches; here neither is followed, so a listing never leaves the
    /// directory through a link.
    #[must_use]
    pub fn pattern(mut self, pattern: impl Into<String>) -> Self {
        self.pattern = Some(pattern.into());
        self
    }

    fn matcher(self) -> Result<Matcher, FileResourceError> {
        let pattern = self.pattern.as_deref().unwrap_or("*");
        let regex =
            Regex::new(&glob_regex(pattern)).map_err(|_| FileResourceError::InvalidPattern {
                pattern: pattern.to_owned(),
            })?;
        let segments = pattern.split('/');
        let depth = if segments.clone().any(|segment| segment == "**") {
            usize::MAX
        } else {
            segments.count()
        };
        Ok(Matcher {
            regex,
            recursive: self.recursive,
            depth,
        })
    }
}

/// A compiled [`DirectoryListing`].
#[derive(Debug)]
struct Matcher {
    regex: Regex,
    recursive: bool,
    /// How many path segments the pattern has, which bounds how deep a
    /// listing that is not recursive looks, or `usize::MAX` for a pattern
    /// with a `**` segment, which can match at any depth.
    depth: usize,
}

impl Matcher {
    /// The sorted paths below `dir` of the files the listing keeps.
    fn list(&self, dir: &Path) -> io::Result<Vec<String>> {
        let mut files = Vec::new();
        self.walk(dir, "", &mut files)?;
        files.sort();
        Ok(files)
    }

    fn walk(&self, dir: &Path, prefix: &str, files: &mut Vec<String>) -> io::Result<()> {
        for entry in fs::read_dir(dir)? {
            let entry = entry?;
            let name = entry.file_name().to_string_lossy().into_owned();
            let relative = if prefix.is_empty() {
                name
            } else {
                format!("{prefix}/{name}")
            };
            if entry.file_type()?.is_dir() {
                if self.descends(&relative) {
                    // Python's rglob skips a subdirectory it cannot read
                    // and lists the rest.
                    let _ = self.walk(&entry.path(), &relative, files);
                }
            } else if self.keeps(&relative) && entry.path().is_file() {
                files.push(relative);
            }
        }
        Ok(())
    }

    /// Whether the listing looks inside the directory at `relative`.
    fn descends(&self, relative: &str) -> bool {
        self.recursive || relative.split('/').count() < self.depth
    }

    /// Whether the listing keeps the file at `relative`: a recursive
    /// listing when the pattern matches the path from any segment on, and
    /// any other when it matches the whole path.
    fn keeps(&self, relative: &str) -> bool {
        if !self.recursive {
            return self.regex.is_match(relative);
        }
        let mut starts =
            std::iter::once(0).chain(relative.match_indices('/').map(|(at, _)| at + 1));
        starts.any(|start| self.regex.is_match(&relative[start..]))
    }
}

/// The regular expression that matches what the glob `pattern` matches,
/// with Python's `fnmatch` rules for a `[` that has no `]`, which matches
/// itself.  A `**` segment matches any number of whole segments, and at the
/// end at least one, since only files are listed.
fn glob_regex(pattern: &str) -> String {
    let mut regex = String::from("^");
    let mut segments = pattern.split('/').peekable();
    while let Some(segment) = segments.next() {
        let last = segments.peek().is_none();
        match (segment, last) {
            ("**", false) => regex.push_str("(?:[^/]+/)*"),
            ("**", true) => regex.push_str("(?:[^/]+/)*[^/]+"),
            (segment, last) => {
                segment_regex(segment, &mut regex);
                if !last {
                    regex.push('/');
                }
            }
        }
    }
    regex.push('$');
    regex
}

/// Appends the regular expression for one segment of a glob, which has no
/// `/`, to `regex`.
fn segment_regex(segment: &str, regex: &mut String) {
    let mut rest = segment;
    while let Some(c) = rest.chars().next() {
        rest = &rest[c.len_utf8()..];
        match c {
            '*' => regex.push_str("[^/]*"),
            '?' => regex.push_str("[^/]"),
            '[' => match class(rest) {
                Some((set, after)) => {
                    regex.push_str(&set);
                    rest = after;
                }
                None => regex.push_str(r"\["),
            },
            c => regex.push_str(&regex::escape(c.encode_utf8(&mut [0; 4]))),
        }
    }
}

/// The character class that `rest`, which follows a `[`, starts with, and
/// what follows it, or `None` when it has no closing `]`.  A `]` first in
/// the set, or after a leading `!`, is a member.
fn class(rest: &str) -> Option<(String, &str)> {
    let negated = rest.starts_with('!');
    let body = if negated { &rest[1..] } else { rest };
    let (end, _) = body.char_indices().skip(1).find(|&(_, c)| c == ']')?;
    let members: String = body[..end]
        .chars()
        .map(|c| match c {
            '-' => "-".to_owned(),
            c => regex::escape(c.encode_utf8(&mut [0; 4])),
        })
        .collect();
    let set = format!("[{}{members}]", if negated { "^" } else { "" });
    Some((set, &body[end + 1..]))
}

#[cfg(test)]
mod tests {
    use std::{fs, path::Path};

    use rstest::rstest;
    use serde_json::{Value, json};
    use tempfile::TempDir;

    use super::{DirectoryListing, FileResourceError, glob_regex};
    use crate::{FastMCP, client::Client, resources::Resource, server::logs::Logs};

    /// What a client reads from `resource` at `uri`: the first item of the
    /// contents, or the error's text.
    async fn read(resource: Resource, uri: &str) -> Result<Value, String> {
        let client = Client::connect(&FastMCP::new("s").resource(resource))
            .await
            .unwrap();
        let read = client.read_resource(uri).await;
        client.close().await.unwrap();
        read.map(|result| json!(result.contents[0]))
            .map_err(|error| error.to_string())
    }

    fn file_in(dir: &TempDir, name: &str, bytes: &[u8]) -> std::path::PathBuf {
        let path = dir.path().join(name);
        fs::write(&path, bytes).unwrap();
        path
    }

    #[rstest]
    #[case::text("f://a", None, json!({ "uri": "f://a", "mimeType": "text/plain", "text": "{\"a\":1}" }))]
    #[case::json("f://a", Some("application/json"), json!({ "uri": "f://a", "mimeType": "application/json", "text": "{\"a\":1}" }))]
    #[case::xml("f://a", Some("application/atom+xml; charset=utf-8"), json!({ "uri": "f://a", "mimeType": "application/atom+xml; charset=utf-8", "text": "{\"a\":1}" }))]
    #[case::javascript("f://a", Some("application/javascript"), json!({ "uri": "f://a", "mimeType": "application/javascript", "text": "{\"a\":1}" }))]
    #[case::binary("f://a", Some("image/png"), json!({ "uri": "f://a", "mimeType": "image/png", "blob": "eyJhIjoxfQ==" }))]
    #[case::app("ui://a", None, json!({ "uri": "ui://a", "mimeType": "text/html;profile=mcp-app", "text": "{\"a\":1}" }))]
    #[tokio::test]
    async fn a_file_is_text_or_a_blob_by_its_mime_type(
        #[case] uri: &str,
        #[case] mime_type: Option<&str>,
        #[case] expected: Value,
    ) {
        let dir = tempfile::tempdir().unwrap();
        let resource = Resource::file(uri, file_in(&dir, "a.json", br#"{"a":1}"#)).unwrap();
        let resource = match mime_type {
            Some(mime_type) => resource.mime_type(mime_type),
            None => resource,
        };

        assert_eq!(read(resource, uri).await, Ok(expected));
    }

    #[rstest]
    #[case::not_utf8(Some(&b"\xff\xfe"[..]), "a file resource with a text MIME type is not UTF-8")]
    #[case::missing(None, "reading a file resource failed")]
    #[tokio::test]
    async fn an_unreadable_file_fails_the_read_and_logs_why(
        #[case] bytes: Option<&[u8]>,
        #[case] logged: &str,
    ) {
        let (logs, _guard) = Logs::capture();
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("a.txt");
        if let Some(bytes) = bytes {
            fs::write(&path, bytes).unwrap();
        }

        let read = read(Resource::file("f://a", &path).unwrap(), "f://a").await;

        assert_eq!(
            (read, logs.messages().contains(&logged.to_owned())),
            (
                Err(format!("Error reading file {} (-32603)", path.display())),
                true
            )
        );
    }

    #[rstest]
    #[case::file(Resource::file("f://a", "a.txt").err(), "path a.txt must be absolute")]
    #[case::directory(
        Resource::directory("d://a", "a", DirectoryListing::new()).err(),
        "path a must be absolute"
    )]
    #[case::pattern(
        Resource::directory("d://a", std::env::temp_dir(), DirectoryListing::new().pattern("[z-a]")).err(),
        "pattern \"[z-a]\" is not a valid glob pattern"
    )]
    fn a_resource_that_cannot_work_is_refused(
        #[case] error: Option<FileResourceError>,
        #[case] message: &str,
    ) {
        assert_eq!(
            error.map(|error| error.to_string()).as_deref(),
            Some(message)
        );
    }

    /// A directory with files at three depths.
    fn tree() -> TempDir {
        let dir = tempfile::tempdir().unwrap();
        fs::create_dir_all(dir.path().join("sub/deep")).unwrap();
        for name in ["a.txt", "b.md", "sub/c.md", "sub/c.txt", "sub/deep/d.md"] {
            file_in(&dir, name, b"");
        }
        dir
    }

    /// The files that a listing of `dir` names.
    async fn files(dir: &Path, listing: DirectoryListing) -> Value {
        let resource = Resource::directory("d://a", dir, listing).unwrap();
        let read = read(resource, "d://a").await.unwrap();
        serde_json::from_str::<Value>(read["text"].as_str().unwrap()).unwrap()["files"].clone()
    }

    #[rstest]
    #[case::flat(DirectoryListing::new(), json!(["a.txt", "b.md"]))]
    #[case::flat_pattern(DirectoryListing::new().pattern("*.md"), json!(["b.md"]))]
    #[case::recursive(DirectoryListing::new().recursive(), json!(["a.txt", "b.md", "sub/c.md", "sub/c.txt", "sub/deep/d.md"]))]
    #[case::recursive_pattern(DirectoryListing::new().recursive().pattern("*.md"), json!(["b.md", "sub/c.md", "sub/deep/d.md"]))]
    #[case::recursive_path(DirectoryListing::new().recursive().pattern("deep/*"), json!(["sub/deep/d.md"]))]
    #[case::below(DirectoryListing::new().pattern("sub/*.md"), json!(["sub/c.md"]))]
    #[case::one_character(DirectoryListing::new().recursive().pattern("?.md"), json!(["b.md", "sub/c.md", "sub/deep/d.md"]))]
    #[case::set(DirectoryListing::new().pattern("[ab].*"), json!(["a.txt", "b.md"]))]
    #[case::negated_set(DirectoryListing::new().pattern("[!a]*"), json!(["b.md"]))]
    #[case::nothing(DirectoryListing::new().pattern("*.rs"), json!([]))]
    #[case::any_depth(DirectoryListing::new().pattern("**/*.md"), json!(["b.md", "sub/c.md", "sub/deep/d.md"]))]
    #[case::any_depth_recursive(DirectoryListing::new().recursive().pattern("**/*.md"), json!(["b.md", "sub/c.md", "sub/deep/d.md"]))]
    #[case::everything(DirectoryListing::new().pattern("**"), json!(["a.txt", "b.md", "sub/c.md", "sub/c.txt", "sub/deep/d.md"]))]
    #[case::everything_below(DirectoryListing::new().pattern("sub/**"), json!(["sub/c.md", "sub/c.txt", "sub/deep/d.md"]))]
    #[case::between(DirectoryListing::new().pattern("sub/**/*.md"), json!(["sub/c.md", "sub/deep/d.md"]))]
    #[case::leading(DirectoryListing::new().pattern("**/deep/*"), json!(["sub/deep/d.md"]))]
    #[case::within_a_segment(DirectoryListing::new().pattern("b**"), json!(["b.md"]))]
    #[tokio::test]
    async fn a_directory_lists_the_files_its_listing_keeps(
        #[case] listing: DirectoryListing,
        #[case] expected: Value,
    ) {
        let dir = tree();

        assert_eq!(files(dir.path(), listing).await, expected);
    }

    #[tokio::test]
    async fn a_listing_is_json_indented_as_python_writes_it() {
        let dir = tree();
        let resource = Resource::directory("d://a", dir.path(), DirectoryListing::new()).unwrap();

        assert_eq!(
            read(resource, "d://a").await,
            Ok(json!({
                "uri": "d://a",
                "mimeType": "application/json",
                "text": "{\n  \"files\": [\n    \"a.txt\",\n    \"b.md\"\n  ]\n}",
            }))
        );
    }

    #[rstest]
    #[case::missing("missing")]
    #[case::a_file("a.txt")]
    #[tokio::test]
    async fn a_directory_that_cannot_be_listed_fails_the_read(#[case] name: &str) {
        let (logs, _guard) = Logs::capture();
        let logged = "reading a directory resource failed";
        let dir = tree();
        let path = dir.path().join(name);
        let resource = Resource::directory("d://a", &path, DirectoryListing::new()).unwrap();

        let read = read(resource, "d://a").await;

        assert_eq!(
            (read, logs.messages().contains(&logged.to_owned())),
            (
                Err(format!(
                    "Error reading directory {} (-32603)",
                    path.display()
                )),
                true
            )
        );
    }

    #[cfg(unix)]
    #[rstest]
    #[case::recursive(
        DirectoryListing::new().recursive(),
        json!(["a.txt", "b.md", "link.txt", "sub/c.md", "sub/c.txt", "sub/deep/d.md"])
    )]
    #[case::any_depth(DirectoryListing::new().pattern("**/*.txt"), json!(["a.txt", "link.txt", "sub/c.txt"]))]
    #[case::named(DirectoryListing::new().pattern("linked/*"), json!([]))]
    #[tokio::test]
    async fn links_to_files_are_listed_and_links_to_directories_are_not_followed(
        #[case] listing: DirectoryListing,
        #[case] expected: Value,
    ) {
        let dir = tree();
        std::os::unix::fs::symlink(dir.path().join("a.txt"), dir.path().join("link.txt")).unwrap();
        std::os::unix::fs::symlink(dir.path().join("sub"), dir.path().join("linked")).unwrap();

        assert_eq!(files(dir.path(), listing).await, expected);
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn an_unreadable_subdirectory_is_left_out() {
        use std::os::unix::fs::PermissionsExt;
        let dir = tree();
        let deep = dir.path().join("sub/deep");
        fs::set_permissions(&deep, fs::Permissions::from_mode(0o000)).unwrap();

        let listed = files(dir.path(), DirectoryListing::new().recursive()).await;

        fs::set_permissions(&deep, fs::Permissions::from_mode(0o755)).unwrap();
        assert_eq!(listed, json!(["a.txt", "b.md", "sub/c.md", "sub/c.txt"]));
    }

    #[rstest]
    #[case::star("*.md", r"^[^/]*\.md$")]
    #[case::question("a?", "^a[^/]$")]
    #[case::set("[a-c]x", "^[a-c]x$")]
    #[case::negated("[!a]", "^[^a]$")]
    #[case::closing_bracket_first("[]a]", r"^[\]a]$")]
    #[case::unclosed("[ab", r"^\[ab$")]
    #[case::empty("[]", r"^\[\]$")]
    #[case::special("a+b(c)", r"^a\+b\(c\)$")]
    #[case::segments("a/*", "^a/[^/]*$")]
    #[case::any_depth("**/a", "^(?:[^/]+/)*a$")]
    #[case::trailing("a/**", "^a/(?:[^/]+/)*[^/]+$")]
    #[case::within("a**", "^a[^/]*[^/]*$")]
    fn a_glob_becomes_a_regular_expression(#[case] pattern: &str, #[case] regex: &str) {
        assert_eq!(glob_regex(pattern), regex);
    }
}
