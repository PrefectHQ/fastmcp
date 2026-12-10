//! Reading a skill from a directory, as the Python port's
//! `Skill.from_directory` does.

use std::{
    collections::BTreeMap,
    ffi::OsString,
    fs::{self, File},
    io::Read,
    path::Path,
};

use super::{Limits, Skill, SkillError};

/// Reads every file under `root`.  A symbolic link or special file anywhere
/// in it is an error, so a skill never reaches outside its directory, and
/// the reading stops once the files pass `limits`.
pub(crate) fn read(root: &Path, limits: Limits) -> Result<Skill, SkillError> {
    let metadata = fs::symlink_metadata(root)?;
    if metadata.is_symlink() {
        return Err(SkillError::new(
            "skill root must be a directory, not a symlink",
        ));
    }
    if !metadata.is_dir() {
        return Err(SkillError::new("skill root must be a directory"));
    }
    let mut files = BTreeMap::new();
    walk(root, "", &mut files, limits)?;
    let skill = Skill::build(files, limits)?;
    let folder = root.file_name().unwrap_or_default().to_string_lossy();
    if folder != skill.name() {
        return Err(SkillError::new(format!(
            "skill folder {folder:?} must match its SKILL.md name {:?}",
            skill.name()
        )));
    }
    Ok(skill)
}

fn walk(
    directory: &Path,
    prefix: &str,
    files: &mut BTreeMap<String, Vec<u8>>,
    limits: Limits,
) -> Result<(), SkillError> {
    for entry in fs::read_dir(directory)? {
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
            walk(&entry.path(), &format!("{relative}/"), files, limits)?;
        } else if kind.is_file() {
            // The size on disk is checked before the file is opened, and the
            // read stops one byte past the budget, so neither a large file nor
            // one that grows after the check is read whole.
            let (read, size) = (total(files), entry.metadata()?.len());
            limits.check(files.len() + 1, read.saturating_add(size))?;
            let budget = limits.bytes.saturating_sub(read).saturating_add(1);
            let (file, mut content) = (File::open(entry.path())?, Vec::new());
            file.take(budget).read_to_end(&mut content)?;
            files.insert(relative, content);
            limits.check(files.len(), total(files))?;
        } else {
            return Err(SkillError::new(format!(
                "skill contains a non-regular file: {relative}"
            )));
        }
    }
    Ok(())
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

/// The bytes read so far.
fn total(files: &BTreeMap<String, Vec<u8>>) -> u64 {
    files.values().map(|content| content.len() as u64).sum()
}

#[cfg(test)]
mod tests {
    use std::{fs, path::PathBuf};

    use tempfile::TempDir;

    use super::{read, utf8_name};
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
}
