//! Reading a skill from a directory, as the Python port's
//! `Skill.from_directory` does.

use std::{collections::BTreeMap, fs, path::Path};

use super::{Limits, Skill, SkillError};

/// Reads every file under `root`.  A symbolic link or special file anywhere
/// in it is an error, so a skill never reaches outside its directory, and
/// the reading stops once the files pass `limits`.
pub(crate) fn read(root: &Path, limits: Limits) -> Result<Skill, SkillError> {
    let metadata = fs::symlink_metadata(root)?;
    if !metadata.is_dir() {
        return Err(SkillError::new(
            "skill root must be a directory, not a symlink",
        ));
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
        let relative = format!("{prefix}{}", entry.file_name().to_string_lossy());
        let kind = entry.file_type()?;
        if kind.is_symlink() {
            return Err(SkillError::new(format!(
                "skill contains a symlink: {relative}"
            )));
        }
        if kind.is_dir() {
            walk(&entry.path(), &format!("{relative}/"), files, limits)?;
        } else if kind.is_file() {
            files.insert(relative, fs::read(entry.path())?);
            let bytes = files.values().map(|content| content.len() as u64).sum();
            limits.check(files.len(), bytes)?;
        } else {
            return Err(SkillError::new(format!(
                "skill contains a non-regular file: {relative}"
            )));
        }
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use std::{fs, path::PathBuf};

    use tempfile::TempDir;

    use super::read;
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

    #[test]
    fn a_missing_directory_is_an_error() {
        let (_temp, root) = skill_dir("triage", &[]);

        let error = read(&root.join("missing"), Limits::DEFAULT).unwrap_err();

        assert!(error.to_string().contains("No such file or directory"));
    }

    #[test]
    fn a_file_is_not_a_skill_root() {
        let (_temp, root) = skill_dir("triage", &[("SKILL.md", SKILL_MD)]);

        assert_eq!(
            read(&root.join("SKILL.md"), Limits::DEFAULT),
            Err(SkillError::new(
                "skill root must be a directory, not a symlink"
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
