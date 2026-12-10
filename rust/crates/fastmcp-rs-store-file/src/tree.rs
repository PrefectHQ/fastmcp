//! The file operations behind each store operation, on the root directory
//! the store holds open.
//!
//! Every path is one collection directory name and one file name, opened
//! relative to a directory handle with cap-std, which refuses any path that
//! a symbolic link or a Windows junction leads out of that directory.
//! Nothing is checked first and opened again later, so swapping a
//! collection directory for a link at any moment cannot send an operation
//! outside the root.  The functions are synchronous: the store runs each on
//! tokio's blocking pool as one task, which finishes even when its caller
//! stops waiting, so a cancelled call never leaves a temporary file.

use std::{
    ffi::OsStr,
    io::{self, ErrorKind, Read, Write},
    path::Path,
    time::SystemTime,
};

use cap_std::fs::{Dir, DirBuilder, DirEntry, OpenOptions};
use fastmcp::store::Entry;
use same_file::Handle;

/// The collection directory `name`, or `None` when it does not exist.
fn collection(root: &Dir, name: &str) -> io::Result<Option<Dir>> {
    match root.open_dir(name) {
        Err(error) if error.kind() == ErrorKind::NotFound => Ok(None),
        result => result.map(Some),
    }
}

/// The contents of `file` in collection `dir`, or `None` when either does
/// not exist.
pub(crate) fn read(root: &Dir, dir: &str, file: &str) -> io::Result<Option<Vec<u8>>> {
    let Some(dir) = collection(root, dir)? else {
        return Ok(None);
    };
    match dir.read(file) {
        Err(error) if error.kind() == ErrorKind::NotFound => Ok(None),
        result => result.map(Some),
    }
}

/// Writes `data` to `file` in collection `dir`, creating the directory,
/// with permission 0700 on Unix, if it does not exist.
pub(crate) fn write(root: &Dir, dir: &str, file: &str, data: &[u8]) -> io::Result<()> {
    #[cfg_attr(not(unix), expect(unused_mut, reason = "only Unix sets a mode"))]
    let mut builder = DirBuilder::new();
    #[cfg(unix)]
    cap_std::fs::DirBuilderExt::mode(&mut builder, 0o700);
    match root.create_dir_with(dir, &builder) {
        Err(error) if error.kind() == ErrorKind::AlreadyExists => {}
        result => result?,
    }
    let dir = root.open_dir(dir)?;
    let temp = temp_name();
    let result = write_then_rename(&dir, &temp, file, data);
    if result.is_err() {
        let _ = dir.remove_file(&temp);
    }
    result
}

/// Writes `data` to the new file `temp`, syncs it, and renames it over
/// `file`, so a reader sees the old entry or the new one, never part of
/// either.
fn write_then_rename(dir: &Dir, temp: &str, file: &str, data: &[u8]) -> io::Result<()> {
    let mut options = OpenOptions::new();
    options.write(true).create_new(true);
    #[cfg(unix)]
    cap_std::fs::OpenOptionsExt::mode(&mut options, 0o600);
    let mut out = dir.open_with(temp, &options)?;
    out.write_all(data)?;
    out.sync_all()?;
    drop(out);
    dir.rename(temp, dir, file)
}

/// Takes `file` in collection `dir` and returns what it held, or `None`
/// when there was no file.  It first renames the file to a name of its
/// own, so of several callers only one gets it, then reads and removes it.
/// Something it cannot read, such as a directory, is renamed back.
pub(crate) fn take(root: &Dir, dir: &str, file: &str) -> io::Result<Option<Vec<u8>>> {
    let Some(dir) = collection(root, dir)? else {
        return Ok(None);
    };
    let claimed = temp_name();
    match dir.rename(file, &dir, &claimed) {
        Err(error) if error.kind() == ErrorKind::NotFound => return Ok(None),
        result => result?,
    }
    let data = match dir.read(&claimed) {
        Ok(data) => data,
        Err(error) => {
            let _ = dir.rename(&claimed, &dir, file);
            return Err(error);
        }
    };
    dir.remove_file(&claimed)?;
    Ok(Some(data))
}

/// Removes the files of entries that have expired at `now`, in every
/// directory in the root.  Entries that are links are skipped, as Python
/// skips a collection directory that a link leads out of the root, and so
/// is anything that cannot be read.
pub(crate) fn cull(root: &Dir, now: SystemTime) -> io::Result<()> {
    for entry in root.entries()? {
        let _ = cull_collection(entry, now);
    }
    Ok(())
}

fn cull_collection(entry: io::Result<DirEntry>, now: SystemTime) -> io::Result<()> {
    let entry = entry?;
    if entry.file_type()?.is_dir() {
        let dir = entry.open_dir()?;
        for file in dir.entries()? {
            let _ = cull_file(&dir, file, now);
        }
    }
    Ok(())
}

/// Removes the file `entry` names if it is a regular `*.json` file holding
/// an entry that has expired at `now`, and the name still leads to the
/// file it read.
fn cull_file(dir: &Dir, entry: io::Result<DirEntry>, now: SystemTime) -> io::Result<()> {
    let entry = entry?;
    let name = entry.file_name();
    let json = Path::new(&name).extension() == Some(OsStr::new("json"));
    if json
        && entry.file_type()?.is_file()
        && let Some(read) = read_expired(dir, &name, now)?
    {
        remove_if_same(dir, &name, &read)?;
    }
    Ok(())
}

/// The open file `name`, if it holds an entry that has expired at `now`.
fn read_expired(dir: &Dir, name: &OsStr, now: SystemTime) -> io::Result<Option<Handle>> {
    let mut file = dir.open(name)?;
    let mut data = Vec::new();
    file.read_to_end(&mut data)?;
    let expired = Entry::from_document(&data).is_ok_and(|entry| entry.is_expired(now));
    Ok(expired.then_some(Handle::from_file(file.into_std())?))
}

/// Removes `name` unless a put has replaced the file `read` came from.  The
/// comparison is by device and inode on Unix and by volume and file index
/// on Windows, with `read` still open, so the system cannot have given its
/// identity to the new file.
fn remove_if_same(dir: &Dir, name: &OsStr, read: &Handle) -> io::Result<()> {
    if *read == Handle::from_file(dir.open(name)?.into_std())? {
        dir.remove_file(name)?;
    }
    Ok(())
}

/// A name for a file of this call's own.  Readers and cull skip it: its
/// name ends in `.tmp`, as Python's temporary files do, not `.json`.
fn temp_name() -> String {
    format!("tmp{:032x}.tmp", rand::random::<u128>())
}

#[cfg(test)]
mod tests {
    use std::{
        ffi::OsStr,
        time::{Duration, SystemTime},
    };

    use cap_std::{ambient_authority, fs::Dir};
    use fastmcp::store::{Entry, Ttl};
    use rstest::rstest;
    use serde_json::Map;

    /// Cull reads an expired entry, and then, in one case, a put renames a
    /// new file over it before cull removes it.  Comparing the open file
    /// with what the name now leads to tells the two apart, so the new
    /// entry stays.
    #[rstest]
    #[case::unchanged(false, false)]
    #[case::replaced(true, true)]
    fn cull_removes_only_the_file_it_read(#[case] replace: bool, #[case] kept: bool) {
        let tmp = tempfile::tempdir().unwrap();
        let dir = Dir::open_ambient_dir(tmp.path(), ambient_authority()).unwrap();
        let now = SystemTime::now();
        let ttl = Ttl::After(Duration::from_secs(1));
        let entry = Entry::new(Map::new(), ttl, now - Duration::from_secs(2)).unwrap();
        dir.write("k.json", entry.to_document()).unwrap();
        dir.write("new.tmp", entry.to_document()).unwrap();
        let name = OsStr::new("k.json");

        let read = super::read_expired(&dir, name, now).unwrap().unwrap();
        if replace {
            dir.rename("new.tmp", &dir, "k.json").unwrap();
        }
        super::remove_if_same(&dir, name, &read).unwrap();

        assert_eq!(dir.exists("k.json"), kept);
    }
}
