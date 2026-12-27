//! Finding the skill folders below root directories.

use std::{
    fs, io,
    path::{Path, PathBuf},
};

use super::{
    Limits, SkillError, directory,
    source::{Skills, overlaps},
};

const DUPLICATE: &str = "skipping a duplicate skill from a later root";
const NESTED: &str = "skipping a skill nested in another skill";
const UNREADABLE: &str = "skipping an unreadable skills folder";
const INVALID: &str = "skipping a folder that is not a valid skill";

/// What reading a set of roots found.
pub(crate) struct Scan {
    /// The valid skills, by the slash-separated path of each folder
    /// relative to its root.
    pub(crate) skills: Skills,
    /// One line for each folder that is not a valid skill, naming the
    /// folder and what is wrong with it.
    pub(crate) invalid: Vec<String>,
}

impl Scan {
    /// The skills, or an error that names every invalid folder.
    pub(crate) fn strict(self) -> Result<Skills, SkillError> {
        if self.invalid.is_empty() {
            return Ok(self.skills);
        }
        Err(SkillError::new(format!(
            "{} skill folder(s) are not valid Agent Skills (https://agentskills.io/specification):\n{}",
            self.invalid.len(),
            self.invalid.join("\n")
        )))
    }

    /// The valid skills, after logging each invalid folder.
    pub(crate) fn lenient(self) -> Skills {
        for line in &self.invalid {
            tracing::warn!("{INVALID}: {line}");
        }
        self.skills
    }
}

/// Reads every skill folder below `roots`.
///
/// A folder that holds a `SKILL.md` is a skill, and its subfolders belong
/// to it, so the walk does not look inside.  Hidden folders, such as
/// `.git`, are skipped.  A symbolic link is followed only when it points at
/// a skill folder, and a symbolic link inside a skill is an error, so no
/// file outside the skill's folder is read.  When a path appears below more
/// than one root, the first root wins, and a skill nested inside another
/// skill's path is skipped with a log message.  A root that does not exist
/// holds no skills.  The folder's name must equal the name in its
/// `SKILL.md`, and the folder named is the link, not its target.
pub(crate) fn scan(roots: &[PathBuf]) -> Scan {
    let mut skills = Skills::new();
    let mut invalid = Vec::new();
    for root in roots {
        for folder in skill_folders(root) {
            if skills.contains_key(&folder.path) {
                tracing::debug!(skill = folder.path, "{DUPLICATE}");
            } else if overlaps(&folder.path, &skills) {
                tracing::warn!(skill = folder.path, "{NESTED}");
            } else {
                match read(&folder) {
                    Ok(skill) => {
                        skills.insert(folder.path, skill);
                    }
                    Err(error) => invalid.push(format!(
                        "- {}: {error}",
                        root.join(folder.path.replace('/', std::path::MAIN_SEPARATOR_STR))
                            .display()
                    )),
                }
            }
        }
    }
    Scan { skills, invalid }
}

fn read(folder: &Folder) -> Result<super::Skill, SkillError> {
    let skill = directory::read_tree(&folder.resolved, Limits::DEFAULT)?;
    if skill.name() != folder.name() {
        return Err(SkillError::new(format!(
            "folder name must match its SKILL.md name {:?}",
            skill.name()
        )));
    }
    Ok(skill)
}

struct Folder {
    /// Relative to the root, with `/` separators.
    path: String,
    /// The folder with every symbolic link resolved.
    resolved: PathBuf,
}

impl Folder {
    fn name(&self) -> &str {
        self.path.rsplit('/').next().unwrap_or(&self.path)
    }
}

/// The skill folders below `root`, in path order.  The walk keeps its own
/// list of folders to visit, so a deep tree cannot overflow the stack.
fn skill_folders(root: &Path) -> Vec<Folder> {
    let mut found = Vec::new();
    let mut pending = vec![(root.to_owned(), String::new())];
    while let Some((directory, prefix)) = pending.pop() {
        visit(&directory, &prefix, &mut found, &mut pending);
    }
    found.sort_by(|a, b| a.path.cmp(&b.path));
    found
}

/// Records the skill folders directly below `directory`, and adds the
/// folders to search next to `pending`.
fn visit(
    directory: &Path,
    prefix: &str,
    found: &mut Vec<Folder>,
    pending: &mut Vec<(PathBuf, String)>,
) {
    let mut entries = match fs::read_dir(directory) {
        Ok(entries) => entries.filter_map(Result::ok).collect::<Vec<_>>(),
        Err(error) => {
            if error.kind() != io::ErrorKind::NotFound {
                tracing::warn!(folder = %directory.display(), %error, "{UNREADABLE}");
            }
            return;
        }
    };
    entries.sort_by_key(fs::DirEntry::file_name);
    for entry in entries {
        let Ok(name) = entry.file_name().into_string() else {
            continue;
        };
        let full = entry.path();
        // `metadata` follows a link, so a link to a folder counts as one.
        if name.starts_with('.') || !fs::metadata(&full).is_ok_and(|m| m.is_dir()) {
            continue;
        }
        let path = format!("{prefix}{name}");
        if fs::metadata(full.join("SKILL.md")).is_ok_and(|m| m.is_file()) {
            let resolved = fs::canonicalize(&full).ok();
            found.extend(resolved.map(|resolved| Folder { path, resolved }));
        } else if entry.file_type().is_ok_and(|t| !t.is_symlink()) {
            pending.push((full, format!("{path}/")));
        }
    }
}

#[cfg(test)]
mod tests;
