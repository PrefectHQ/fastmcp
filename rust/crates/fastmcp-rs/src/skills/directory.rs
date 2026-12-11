//! Reading a skill from a directory, as the Python port's
//! `Skill.from_directory` does, and writing one to a directory.

use std::{
    collections::BTreeMap,
    ffi::OsString,
    fs::{self, OpenOptions},
    io::{ErrorKind, Read, Write},
    path::{Path, PathBuf},
    sync::Arc,
};

use cap_std::{ambient_authority, fs::Dir};

use super::{Limits, Skill, SkillError};

/// Reads every file under `root`.  A symbolic link or special file anywhere
/// in it is an error, so a skill never reaches outside its directory, and
/// the reading stops once the files pass `limits`.  The directory's name
/// must equal the skill's.
pub(crate) fn read(root: &Path, limits: Limits) -> Result<Skill, SkillError> {
    let skill = read_tree(root, limits)?;
    let folder = root.file_name().unwrap_or_default().to_string_lossy();
    if folder != skill.name() {
        return Err(SkillError::new(format!(
            "skill folder {folder:?} must match its SKILL.md name {:?}",
            skill.name()
        )));
    }
    Ok(skill)
}

/// Reads every file under `root` as [`read`] does, without checking the
/// directory's name.
pub(crate) fn read_tree(root: &Path, limits: Limits) -> Result<Skill, SkillError> {
    let metadata = fs::symlink_metadata(root)?;
    if metadata.is_symlink() {
        return Err(SkillError::new(
            "skill root must be a directory, not a symlink",
        ));
    }
    if !metadata.is_dir() {
        return Err(SkillError::new("skill root must be a directory"));
    }
    let root = Dir::open_ambient_dir(root, ambient_authority())?;
    Skill::build(walk(root, limits)?, limits)
}

/// A folder whose files are still to be read: the open directory that holds
/// it, its name there, and the path of its files within the skill.
struct Pending {
    parent: Arc<Dir>,
    name: OsString,
    prefix: String,
}

/// Reads every file below `root`, one folder at a time with no recursion,
/// so a deep tree cannot overflow the stack.  Each folder and file is
/// opened relative to the directory that holds it, through a handle that
/// cannot follow a link out of the skill, so a file that is swapped for a
/// link while the skill is read is an error and never the link's target.
fn walk(root: Dir, limits: Limits) -> Result<BTreeMap<String, Vec<u8>>, SkillError> {
    let mut files = BTreeMap::new();
    let mut pending = Vec::new();
    let mut directory = Arc::new(root);
    let mut prefix = String::new();
    loop {
        for entry in directory.entries()? {
            let entry = entry?;
            let name = utf8_name(entry.file_name())?;
            let relative = format!("{prefix}{name}");
            let kind = entry.file_type()?;
            if kind.is_symlink() {
                return Err(SkillError::new(format!(
                    "skill contains a symlink: {relative}"
                )));
            }
            if kind.is_dir() {
                pending.push(Pending {
                    parent: Arc::clone(&directory),
                    name: entry.file_name(),
                    prefix: format!("{relative}/"),
                });
            } else if kind.is_file() {
                let content = read_file(&entry, &files, limits)?;
                files.insert(relative, content);
                limits.check(files.len(), total(&files))?;
            } else {
                return Err(SkillError::new(format!(
                    "skill contains a non-regular file: {relative}"
                )));
            }
        }
        let Some(next) = pending.pop() else {
            return Ok(files);
        };
        directory = Arc::new(next.parent.open_dir(&next.name)?);
        prefix = next.prefix;
    }
}

/// The content of the file at `entry`.  The size on disk is checked before
/// the file is opened, and again on the opened file, and the read stops one byte past the budget, so neither
/// a large file nor one that grows after the check is read whole.  The
/// opened file is checked to be a regular file, so a file swapped for
/// something else after the entry was listed is refused.
fn read_file(
    entry: &cap_std::fs::DirEntry,
    files: &BTreeMap<String, Vec<u8>>,
    limits: Limits,
) -> Result<Vec<u8>, SkillError> {
    let (read, listed) = (total(files), entry.metadata()?.len());
    limits.check(files.len() + 1, read.saturating_add(listed))?;
    let file = entry.open()?;
    let metadata = file.metadata()?;
    if !metadata.is_file() {
        return Err(SkillError::new(format!(
            "skill contains a non-regular file: {}",
            entry.file_name().to_string_lossy()
        )));
    }
    limits.check(files.len() + 1, read.saturating_add(metadata.len()))?;
    let budget = limits.bytes.saturating_sub(read).saturating_add(1);
    let mut content = Vec::new();
    file.take(budget).read_to_end(&mut content)?;
    Ok(content)
}

/// `name` as a string.  Two names that are not UTF-8 could become the same
/// path once made lossy, so such a name is refused rather than converted.
fn utf8_name(name: OsString) -> Result<String, SkillError> {
    name.into_string().map_err(|name| {
        SkillError::new(format!(
            "skill file name is not UTF-8: {:?}",
            name.to_string_lossy()
        ))
    })
}

/// Writes `skill` to the new directory `parent/<name>`, creating `parent`
/// when it is missing, and returns that directory.  It refuses a directory
/// that exists, so a skill never overwrites another, and it removes the
/// directory again when a file cannot be written.
pub(crate) fn write(skill: &Skill, parent: &Path) -> Result<PathBuf, SkillError> {
    let root = parent.join(skill.name());
    fs::create_dir_all(parent).at(parent)?;
    match fs::create_dir(&root) {
        Err(error) if error.kind() == ErrorKind::AlreadyExists => {
            return Err(SkillError::new(format!(
                "{} already exists",
                root.display()
            )));
        }
        created => created.at(&root)?,
    }
    match write_files(skill, &root) {
        Ok(()) => Ok(root),
        Err(error) => {
            // The write error is the one to report, not a failure to clean up.
            drop(fs::remove_dir_all(&root));
            Err(error)
        }
    }
}

/// Names the path an I/O error is about, which the error does not.
trait At<T> {
    fn at(self, path: &Path) -> Result<T, SkillError>;
}

impl<T> At<T> for std::io::Result<T> {
    fn at(self, path: &Path) -> Result<T, SkillError> {
        self.map_err(|error| SkillError::new(format!("{}: {error}", path.display())))
    }
}

/// Each file is created new, so a name that two files share on a
/// case-insensitive file system is an error and not a silent overwrite.
fn write_files(skill: &Skill, root: &Path) -> Result<(), SkillError> {
    for (path, content) in skill.files() {
        let target = path
            .split('/')
            .fold(root.to_owned(), |dir, part| dir.join(part));
        let directory = target.parent().unwrap_or(root);
        fs::create_dir_all(directory).at(directory)?;
        let mut file = OpenOptions::new()
            .write(true)
            .create_new(true)
            .open(&target)
            .at(&target)?;
        file.write_all(content).at(&target)?;
    }
    Ok(())
}

/// The bytes read so far.
fn total(files: &BTreeMap<String, Vec<u8>>) -> u64 {
    files.values().map(|content| content.len() as u64).sum()
}

#[cfg(test)]
mod tests {
    use std::{fs, path::PathBuf};

    use tempfile::TempDir;

    use std::collections::BTreeMap;

    use cap_std::{ambient_authority, fs::Dir};

    use super::{read, read_file, utf8_name, write};
    use crate::skills::{Limits, SkillError};

    const SKILL_MD: &str = "---\nname: triage\ndescription: Sort bugs.\n---\nBody\n";

    /// A temporary directory holding a skill folder `name` with these files.
    fn skill_dir(name: &str, files: &[(&str, &str)]) -> (TempDir, PathBuf) {
        let temp = TempDir::new().unwrap();
        let root = temp.path().join(name);
        for (path, content) in files {
            let path = root.join(path);
            fs::create_dir_all(path.parent().unwrap()).unwrap();
            fs::write(path, content).unwrap();
        }
        fs::create_dir_all(&root).unwrap();
        (temp, root)
    }

    #[test]
    fn a_directory_is_read_with_its_nested_files() {
        let (_temp, root) = skill_dir("triage", &[("SKILL.md", SKILL_MD), ("ref/routing.md", "x")]);

        let skill = read(&root, Limits::DEFAULT).unwrap();

        assert_eq!(
            skill.files().keys().collect::<Vec<_>>(),
            vec!["SKILL.md", "ref/routing.md"]
        );
    }

    #[test]
    fn the_folder_must_match_the_name() {
        let (_temp, root) = skill_dir("other", &[("SKILL.md", SKILL_MD)]);

        assert_eq!(
            read(&root, Limits::DEFAULT),
            Err(SkillError::new(
                "skill folder \"other\" must match its SKILL.md name \"triage\""
            ))
        );
    }

    /// The expected error comes from the OS, because each OS words "not
    /// found" differently.
    #[test]
    fn a_missing_directory_is_an_error() {
        let (_temp, root) = skill_dir("triage", &[]);
        let missing = root.join("missing");

        assert_eq!(
            read(&missing, Limits::DEFAULT),
            Err(SkillError::from(fs::metadata(&missing).unwrap_err()))
        );
    }

    #[test]
    fn a_file_is_not_a_skill_root() {
        let (_temp, root) = skill_dir("triage", &[("SKILL.md", SKILL_MD)]);

        assert_eq!(
            read(&root.join("SKILL.md"), Limits::DEFAULT),
            Err(SkillError::new("skill root must be a directory"))
        );
    }

    #[cfg(unix)]
    #[test]
    fn a_symlink_is_not_a_skill_root() {
        let (temp, root) = skill_dir("triage", &[("SKILL.md", SKILL_MD)]);
        let link = temp.path().join("link");
        std::os::unix::fs::symlink(&root, &link).unwrap();

        assert_eq!(
            read(&link, Limits::DEFAULT),
            Err(SkillError::new(
                "skill root must be a directory, not a symlink"
            ))
        );
    }

    /// The file cannot be read, so only a size check made before reading
    /// gives the limits error.
    #[cfg(unix)]
    #[test]
    fn a_file_past_the_limits_is_refused_before_it_is_read() {
        use std::os::unix::fs::PermissionsExt;

        let (_temp, root) = skill_dir("triage", &[("SKILL.md", SKILL_MD)]);
        let big = fs::File::create(root.join("big")).unwrap();
        big.set_len(1 << 40).unwrap();
        big.set_permissions(fs::Permissions::from_mode(0o000))
            .unwrap();

        assert_eq!(
            read(&root, Limits::DEFAULT),
            Err(SkillError::new(
                "a skill may contain at most 16777216 bytes"
            ))
        );
    }

    /// A file name that is not valid Unicode: a byte that is not UTF-8 on
    /// Unix, and an unpaired surrogate on Windows.
    #[cfg(unix)]
    fn non_utf8_name() -> std::ffi::OsString {
        use std::os::unix::ffi::OsStringExt;

        std::ffi::OsString::from_vec(b"a\xff".to_vec())
    }

    #[cfg(windows)]
    fn non_utf8_name() -> std::ffi::OsString {
        use std::os::windows::ffi::OsStringExt;

        std::ffi::OsString::from_wide(&[u16::from(b'a'), 0xd800])
    }

    #[test]
    fn a_name_that_is_not_utf8_is_refused() {
        assert_eq!(
            utf8_name(non_utf8_name()),
            Err(SkillError::new(
                "skill file name is not UTF-8: \"a\u{fffd}\""
            ))
        );
    }

    /// macOS refuses to create a file whose name is not UTF-8 ("Illegal byte
    /// sequence"), so this test runs everywhere else, and on macOS
    /// `a_name_that_is_not_utf8_is_refused` checks the refusal alone.
    #[cfg(not(target_vendor = "apple"))]
    #[test]
    fn a_file_name_that_is_not_utf8_is_rejected() {
        let (_temp, root) = skill_dir("triage", &[("SKILL.md", SKILL_MD)]);
        fs::write(root.join(non_utf8_name()), "x").unwrap();

        assert_eq!(
            read(&root, Limits::DEFAULT),
            Err(SkillError::new(
                "skill file name is not UTF-8: \"a\u{fffd}\""
            ))
        );
    }

    #[test]
    fn reading_stops_past_the_limits() {
        let (_temp, root) = skill_dir("triage", &[("SKILL.md", SKILL_MD), ("a", "x"), ("b", "y")]);

        assert_eq!(
            read(
                &root,
                Limits {
                    files: 2,
                    bytes: 1000
                }
            ),
            Err(SkillError::new("a skill may contain at most 2 files"))
        );
    }

    #[cfg(unix)]
    #[test]
    fn a_symlink_is_rejected() {
        let (temp, root) = skill_dir("triage", &[("SKILL.md", SKILL_MD)]);
        fs::write(temp.path().join("secret"), "x").unwrap();
        std::os::unix::fs::symlink(temp.path().join("secret"), root.join("link")).unwrap();

        assert_eq!(
            read(&root, Limits::DEFAULT),
            Err(SkillError::new("skill contains a symlink: link"))
        );
    }

    #[cfg(unix)]
    #[test]
    fn a_special_file_is_rejected() {
        let (_temp, root) = skill_dir("triage", &[("SKILL.md", SKILL_MD)]);
        let _socket = std::os::unix::net::UnixListener::bind(root.join("sock")).unwrap();

        assert_eq!(
            read(&root, Limits::DEFAULT),
            Err(SkillError::new("skill contains a non-regular file: sock"))
        );
    }

    fn skill_with_files() -> crate::skills::Skill {
        crate::skills::Skill::from_files([
            ("SKILL.md", SKILL_MD.as_bytes().to_vec()),
            ("ref/routing.md", b"Route.\r\n".to_vec()),
            ("data.bin", vec![0, 255, 13, 10]),
        ])
        .unwrap()
    }

    #[test]
    fn a_written_skill_reads_back_the_same() {
        let temp = TempDir::new().unwrap();
        let skill = skill_with_files();

        let root = write(&skill, &temp.path().join("skills")).unwrap();

        assert_eq!(
            (root.clone(), read(&root, Limits::DEFAULT)),
            (temp.path().join("skills").join("triage"), Ok(skill))
        );
    }

    #[test]
    fn a_skill_is_not_written_over_a_directory_that_exists() {
        let (temp, root) = skill_dir("triage", &[("keep.md", "mine")]);

        let error = write(&skill_with_files(), temp.path()).unwrap_err();

        assert_eq!(
            (
                error.to_string(),
                fs::read_to_string(root.join("keep.md")).unwrap()
            ),
            (
                format!("{} already exists", root.display()),
                "mine".to_owned()
            )
        );
    }

    #[test]
    fn a_parent_that_is_a_file_is_an_error() {
        let (temp, root) = skill_dir("triage", &[("SKILL.md", SKILL_MD)]);
        let parent = root.join("SKILL.md");

        let error = write(&skill_with_files(), &parent).unwrap_err();

        let cause = fs::create_dir_all(&parent).unwrap_err();
        assert_eq!(error.to_string(), format!("{}: {cause}", parent.display()));
        drop(temp);
    }

    /// A name past the 255 bytes every common file system allows, for a file
    /// and for a directory.
    #[rstest::rstest]
    #[case::a_file(("x".repeat(300), "too long".to_owned()))]
    #[case::a_directory((format!("{}/file.md", "x".repeat(300)), "too deep".to_owned()))]
    fn a_skill_that_cannot_be_written_leaves_no_directory(#[case] file: (String, String)) {
        let temp = TempDir::new().unwrap();
        let skill = skill_with_files().file(file.0, file.1).unwrap();

        let result = write(&skill, temp.path());

        let named = temp.path().join("triage").join("x".repeat(300));
        assert_eq!(
            (
                result
                    .unwrap_err()
                    .to_string()
                    .starts_with(&format!("{}: ", named.display())),
                temp.path().join("triage").exists()
            ),
            (true, false)
        );
    }

    fn entry(dir: &std::path::Path, name: &str) -> cap_std::fs::DirEntry {
        let dir = Dir::open_ambient_dir(dir, ambient_authority()).unwrap();
        dir.entries()
            .unwrap()
            .map(Result::unwrap)
            .find(|entry| entry.file_name() == name)
            .unwrap()
    }

    #[test]
    fn a_deep_folder_inside_a_skill_does_not_overflow_the_stack() {
        let (_temp, root) = skill_dir("triage", &[("SKILL.md", SKILL_MD)]);
        // Short enough that the path stays under macOS's 1024-byte limit.
        let deep = "d/".repeat(300);
        fs::create_dir_all(root.join(&deep)).unwrap();
        fs::write(root.join(&deep).join("x.md"), "x").unwrap();

        let skill = std::thread::Builder::new()
            .stack_size(32 * 1024)
            .spawn(move || read(&root, Limits::DEFAULT))
            .unwrap()
            .join()
            .unwrap()
            .unwrap();

        assert_eq!(skill.files().len(), 2);
    }

    /// Windows refuses to open a directory as a file before the check that
    /// names it, so only the refusal is the same on every OS.
    #[test]
    fn a_file_that_became_a_folder_after_it_was_listed_is_refused() {
        let (_temp, root) = skill_dir("triage", &[("SKILL.md", SKILL_MD)]);
        fs::create_dir(root.join("x.md")).unwrap();

        let result = read_file(&entry(&root, "x.md"), &BTreeMap::new(), Limits::DEFAULT);

        assert!(result.is_err());
    }

    #[cfg(unix)]
    #[test]
    fn a_file_that_became_a_folder_is_named_as_not_regular() {
        let (_temp, root) = skill_dir("triage", &[("SKILL.md", SKILL_MD)]);
        fs::create_dir(root.join("x.md")).unwrap();

        let error =
            read_file(&entry(&root, "x.md"), &BTreeMap::new(), Limits::DEFAULT).unwrap_err();

        assert_eq!(error.to_string(), "skill contains a non-regular file: x.md");
    }

    #[cfg(unix)]
    #[test]
    fn a_file_that_became_a_link_out_of_the_skill_is_not_read() {
        let (_temp, root) = skill_dir("triage", &[("SKILL.md", SKILL_MD)]);
        let outside = TempDir::new().unwrap();
        fs::write(outside.path().join("secret"), "TOP-SECRET").unwrap();
        std::os::unix::fs::symlink(outside.path().join("secret"), root.join("x.md")).unwrap();

        let result = read_file(&entry(&root, "x.md"), &BTreeMap::new(), Limits::DEFAULT);

        assert!(result.is_err());
    }
}
