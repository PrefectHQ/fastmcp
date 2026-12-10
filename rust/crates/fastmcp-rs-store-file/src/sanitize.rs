//! File names for keys and collections, as py-key-value's `FileTreeV1`
//! sanitization strategies make them.

use std::{
    fmt::Write as _,
    path::{Component, Path},
};

use sha2::{Digest, Sha256};

/// What Python's `os.pathconf` reports for `PC_NAME_MAX`, which the
/// `FileTreeV1` strategies read to size names.
const NAME_MAX: usize = 255;

/// What Python's `os.pathconf` reports for `PC_PATH_MAX`, or the constant
/// py-key-value uses on Windows.
const PATH_MAX: usize = if cfg!(windows) {
    260
} else if cfg!(target_os = "macos") {
    1024
} else {
    4096
};

/// The shortest limit [`max_key_length`] returns: room for `S_`, a hyphen,
/// the 8-digit hash, and a few characters of the name.  A deep directory
/// on Windows can leave too little room for any key; the floor keeps
/// [`sanitize`]'s arithmetic in range, and writing such a file then fails
/// with the operating system's error.
const MIN_KEY_LENGTH: usize = 16;

/// The longest collection directory name, leaving room for the
/// `-info.json` suffix of the collection's metadata file, as
/// `FileTreeV1CollectionSanitizationStrategy` does.
pub(crate) const MAX_COLLECTION_LENGTH: usize = NAME_MAX - "-info.json".len();

/// The longest file name stem, before `.json`, that
/// `FileTreeV1KeySanitizationStrategy` allows for keys in a store rooted at
/// `dir`.
pub(crate) fn max_key_length(dir: &Path) -> usize {
    limit_for(posix_length(dir), PATH_MAX)
}

fn limit_for(dir_length: usize, path_max: usize) -> usize {
    path_max
        .saturating_sub(dir_length)
        .min(NAME_MAX - ".json".len())
        .max(MIN_KEY_LENGTH)
}

/// The length of `dir` as Python's `Path(dir).as_posix()` writes it, in
/// characters: without a trailing slash, `.` components, or doubled
/// slashes.  Python keeps a path that starts with exactly two slashes,
/// which Rust reads as one.
fn posix_length(dir: &Path) -> usize {
    let mut length = 0;
    let mut previous: Option<Component<'_>> = None;
    for component in dir.components().filter(|c| *c != Component::CurDir) {
        let separator = matches!(previous, Some(Component::Normal(_) | Component::ParentDir));
        length += usize::from(separator) + component.as_os_str().to_string_lossy().chars().count();
        previous = Some(component);
    }
    // Python writes an empty path as ".".
    length.max(1)
}

/// Turns a key or collection name into a file name stem the way
/// py-key-value's `HybridSanitizationStrategy` does with `FileTreeV1`'s
/// settings, so that this store and Python's find the same files.  A name
/// of ASCII letters, digits, and underscores up to `max_length` stays as it
/// is.  Any other name has each run of other characters replaced by one
/// underscore, an `S_` prefix, and, when a character was replaced, the first
/// 8 hex digits of the name's SHA-256 after a hyphen, so that names that
/// differ only in those characters still get different files.
pub(crate) fn sanitize(name: &str, max_length: usize) -> String {
    let mut clean = String::with_capacity(name.len());
    let mut replacing = false;
    for c in name.chars() {
        if c.is_ascii_alphanumeric() || c == '_' {
            clean.push(c);
            replacing = false;
        } else if !replacing {
            clean.push('_');
            replacing = true;
        }
    }
    // Python turns a name made only of replaced characters into "".
    if clean == "_" && replacing {
        clean.clear();
    }
    if clean != name {
        let hash = hex(&Sha256::digest(name.as_bytes())[..4]);
        let room = max_length - "S_".len() - "-".len() - hash.len();
        clean.truncate(room);
        return format!("S_{clean}-{hash}");
    }
    if clean.len() > max_length {
        clean.truncate(max_length - "S_".len());
        return format!("S_{clean}");
    }
    clean
}

fn hex(bytes: &[u8]) -> String {
    bytes.iter().fold(String::new(), |mut text, b| {
        let _ = write!(text, "{b:02x}");
        text
    })
}

#[cfg(test)]
mod tests {
    use std::path::Path;

    use rstest::rstest;
    use serde::Deserialize;

    use super::{MAX_COLLECTION_LENGTH, MIN_KEY_LENGTH, limit_for, posix_length, sanitize};

    /// `tests/testdata/python-names.json`, which `interop/store_python.py`
    /// writes with py-key-value's own sanitization strategies.
    #[derive(Deserialize)]
    struct PythonNames {
        sanitized: std::collections::BTreeMap<usize, std::collections::BTreeMap<String, String>>,
        linux_key_max_length: Vec<KeyMax>,
        collection_max_length: usize,
    }

    #[derive(Deserialize)]
    struct KeyMax {
        directory_length: usize,
        max_length: usize,
    }

    fn python_names() -> PythonNames {
        serde_json::from_str(include_str!("../tests/testdata/python-names.json")).unwrap()
    }

    #[test]
    fn sanitizes_as_python() {
        for (max_length, names) in python_names().sanitized {
            for (name, want) in names {
                assert_eq!(
                    sanitize(&name, max_length),
                    want,
                    "{name:?} at {max_length}"
                );
            }
        }
    }

    #[test]
    fn limits_keys_as_python_on_linux() {
        let names = python_names();
        for case in names.linux_key_max_length {
            assert_eq!(limit_for(case.directory_length, 4096), case.max_length);
        }
        assert_eq!(MAX_COLLECTION_LENGTH, names.collection_max_length);
    }

    #[rstest]
    #[case::windows(27, 260, 233)]
    #[case::macos(910, 1024, 114)]
    #[case::shallow(16, 4096, 250)]
    #[case::too_deep(4091, 4096, MIN_KEY_LENGTH)]
    fn limits_keys_by_each_systems_path_limit(
        #[case] dir: usize,
        #[case] path_max: usize,
        #[case] want: usize,
    ) {
        assert_eq!(limit_for(dir, path_max), want);
    }

    /// Python measures `Path(directory).as_posix()`.
    #[rstest]
    #[case::plain("/tmp/x", 6)]
    #[case::trailing_slash("/tmp/x/", 6)]
    #[case::doubled_slash("/tmp//x", 6)]
    #[case::dot_component("/tmp/./x", 6)]
    #[case::leading_dot("./x", 1)]
    #[case::relative("a/b", 3)]
    #[case::parent("../a", 4)]
    #[case::dot(".", 1)]
    #[case::empty("", 1)]
    #[case::root("/", 1)]
    #[case::unicode("/tmp/ключ", 9)]
    fn measures_a_directory_as_python_writes_it(#[case] dir: &str, #[case] want: usize) {
        assert_eq!(posix_length(Path::new(dir)), want);
    }
}
