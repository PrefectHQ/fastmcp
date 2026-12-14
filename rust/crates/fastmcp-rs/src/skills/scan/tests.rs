use std::{fs, path::Path};

use tempfile::TempDir;

use super::{DUPLICATE, INVALID, NESTED, UNREADABLE, scan};
use crate::{server::logs::Logs, skills::fixtures::write_skill};

fn paths(root: &Path) -> Vec<String> {
    scan(&[root.to_owned()]).skills.into_keys().collect()
}

#[test]
fn a_folder_with_a_skill_md_is_a_skill_and_is_not_searched_inside() {
    let root = TempDir::new().unwrap();
    write_skill(root.path(), "review", "review", &[]);
    write_skill(root.path(), "review/inner", "inner", &[]);
    write_skill(root.path(), "team/deploy", "deploy", &[]);

    assert_eq!(paths(root.path()), ["review", "team/deploy"]);
}

#[test]
fn hidden_folders_and_plain_files_are_skipped() {
    let root = TempDir::new().unwrap();
    write_skill(root.path(), ".git/hooks", "hooks", &[]);
    fs::write(root.path().join("notes.txt"), "x").unwrap();
    write_skill(root.path(), "review", "review", &[]);

    assert_eq!(paths(root.path()), ["review"]);
}

#[test]
fn a_root_that_does_not_exist_holds_no_skills() {
    let (logs, _guard) = Logs::capture();
    let root = TempDir::new().unwrap();

    let found = paths(&root.path().join("missing"));

    assert_eq!((found.len(), logs.messages().len()), (0, 0));
}

#[test]
fn a_root_that_is_a_file_holds_no_skills_and_is_logged() {
    let (logs, _guard) = Logs::capture();
    let root = TempDir::new().unwrap();
    let file = root.path().join("file");
    fs::write(&file, "x").unwrap();

    let found = paths(&file);

    assert_eq!(
        (found.len(), logs.messages()),
        (0, vec![UNREADABLE.to_owned()])
    );
}

#[test]
fn the_first_root_wins_a_path() {
    let (logs, _guard) = Logs::capture();
    let (first, second) = (TempDir::new().unwrap(), TempDir::new().unwrap());
    write_skill(first.path(), "review", "review", &[("first.md", "1")]);
    write_skill(second.path(), "review", "review", &[("second.md", "2")]);

    let skills = scan(&[first.path().to_owned(), second.path().to_owned()]).skills;

    assert_eq!(
        (skills["review"].files().len(), logs.messages()),
        (2, vec![DUPLICATE.to_owned()])
    );
    assert!(skills["review"].files().contains_key("first.md"));
}

#[test]
fn a_skill_nested_in_a_skill_of_another_root_is_skipped() {
    let (logs, _guard) = Logs::capture();
    let (first, second) = (TempDir::new().unwrap(), TempDir::new().unwrap());
    write_skill(first.path(), "team/deploy", "deploy", &[]);
    write_skill(second.path(), "team", "team", &[]);

    let skills = scan(&[first.path().to_owned(), second.path().to_owned()]).skills;

    assert_eq!(
        (skills.into_keys().collect::<Vec<_>>(), logs.messages()),
        (vec!["team/deploy".to_owned()], vec![NESTED.to_owned()])
    );
}

#[test]
fn a_folder_that_is_not_a_valid_skill_is_reported_with_the_reason() {
    let root = TempDir::new().unwrap();
    write_skill(root.path(), "My_Notes", "my-notes", &[]);
    fs::create_dir_all(root.path().join("bare")).unwrap();
    fs::write(root.path().join("bare/SKILL.md"), "no frontmatter").unwrap();

    let invalid = scan(&[root.path().to_owned()]).invalid;

    assert_eq!(invalid.len(), 2);
    assert!(invalid[1].ends_with("bare: SKILL.md must begin with YAML frontmatter"));
    assert!(
        invalid[0].ends_with("My_Notes: folder name must match its SKILL.md name \"my-notes\"")
    );
}

#[test]
fn a_lenient_scan_logs_each_invalid_folder_and_keeps_the_rest() {
    let (logs, _guard) = Logs::capture();
    let root = TempDir::new().unwrap();
    write_skill(root.path(), "My_Notes", "my-notes", &[]);
    write_skill(root.path(), "review", "review", &[]);

    let skills = scan(&[root.path().to_owned()]).lenient();

    assert_eq!(skills.len(), 1);
    assert!(logs.messages()[0].starts_with(INVALID));
}

#[test]
fn a_strict_scan_with_nothing_invalid_returns_the_skills() {
    let root = TempDir::new().unwrap();
    write_skill(root.path(), "review", "review", &[]);

    let skills = scan(&[root.path().to_owned()]).strict().unwrap();

    assert_eq!(skills.len(), 1);
}

/// Nests folders `depth` deep below `root`, with a skill at the bottom, and
/// scans on a thread with a small stack, where a recursive walk would
/// overflow it.
/// Deep enough that a recursive walk needs more than `STACK` bytes, and
/// short enough that the path stays under macOS's 1024-byte limit.
const DEPTH: usize = 300;
const STACK: usize = 32 * 1024;

#[test]
fn a_deep_tree_does_not_overflow_the_stack() {
    let root = TempDir::new().unwrap();
    let deep = "d/".repeat(DEPTH);
    write_skill(root.path(), &format!("{deep}review"), "review", &[]);
    let path = root.path().to_owned();

    let found = std::thread::Builder::new()
        .stack_size(STACK)
        .spawn(move || scan(&[path]).skills.len())
        .unwrap()
        .join()
        .unwrap();

    assert_eq!(found, 1);
}

#[cfg(unix)]
mod links {
    use std::{ffi::OsStr, os::unix::ffi::OsStrExt, os::unix::fs::symlink};

    use super::*;

    #[test]
    fn a_link_to_a_skill_folder_is_followed_and_named_by_the_link() {
        let (root, store) = (TempDir::new().unwrap(), TempDir::new().unwrap());
        write_skill(store.path(), "real", "review", &[("a.md", "A")]);
        symlink(store.path().join("real"), root.path().join("review")).unwrap();

        let skills = scan(&[root.path().to_owned()]).skills;

        assert_eq!(skills["review"].files().len(), 2);
    }

    #[test]
    fn a_link_whose_name_is_not_the_skills_name_is_invalid() {
        let (root, store) = (TempDir::new().unwrap(), TempDir::new().unwrap());
        write_skill(store.path(), "review", "review", &[]);
        symlink(store.path().join("review"), root.path().join("renamed")).unwrap();

        let invalid = scan(&[root.path().to_owned()]).invalid;

        assert!(
            invalid[0].ends_with("renamed: folder name must match its SKILL.md name \"review\"")
        );
    }

    #[test]
    fn a_link_to_a_folder_that_is_not_a_skill_is_not_searched() {
        let (root, store) = (TempDir::new().unwrap(), TempDir::new().unwrap());
        write_skill(store.path(), "outside", "outside", &[]);
        symlink(store.path(), root.path().join("elsewhere")).unwrap();
        symlink(root.path(), root.path().join("loop")).unwrap();

        assert_eq!(paths(root.path()), Vec::<String>::new());
    }

    #[test]
    fn a_dangling_link_is_skipped() {
        let root = TempDir::new().unwrap();
        symlink(root.path().join("nowhere"), root.path().join("dangling")).unwrap();

        assert_eq!(paths(root.path()), Vec::<String>::new());
    }

    #[test]
    fn a_link_inside_a_skill_makes_it_invalid_so_no_file_outside_is_served() {
        let (root, secret) = (TempDir::new().unwrap(), TempDir::new().unwrap());
        write_skill(root.path(), "review", "review", &[]);
        fs::write(secret.path().join("passwd"), "secret").unwrap();
        symlink(
            secret.path().join("passwd"),
            root.path().join("review/leak.md"),
        )
        .unwrap();

        let scanned = scan(&[root.path().to_owned()]);

        assert_eq!(scanned.skills.len(), 0);
        assert!(scanned.invalid[0].ends_with("review: skill contains a symlink: leak.md"));
    }

    // APFS refuses names that are not UTF-8, so macOS cannot make one.
    #[cfg(not(target_vendor = "apple"))]
    #[test]
    fn a_folder_whose_name_is_not_utf8_is_skipped() {
        let root = TempDir::new().unwrap();
        fs::create_dir(root.path().join(OsStr::from_bytes(b"bad\xff"))).unwrap();

        assert_eq!(paths(root.path()), Vec::<String>::new());
    }
}
