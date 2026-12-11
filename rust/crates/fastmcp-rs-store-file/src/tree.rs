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
/// not exist or another call is removing the file.
pub(crate) fn read(root: &Dir, dir: &str, file: &str) -> io::Result<Option<Vec<u8>>> {
    let Some(dir) = collection(root, dir)? else {
        return Ok(None);
    };
    match dir.read(file) {
        Err(error) if missing(&error, cfg!(windows)) => Ok(None),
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
/// when there was no file or another call took it first.  It first renames
/// the file to a name of its own, so of several callers only one gets it,
/// then reads and removes it.  Something it cannot read, such as a
/// directory, is renamed back.
///
/// On Windows, `std::fs::rename` retries a rename that fails with
/// `ERROR_ACCESS_DENIED` by opening the file by name and renaming it through
/// the handle.  A losing delete can open the file before the winner's
/// rename and then move it away from the winner's claimed name, so two
/// calls can each claim the same file under different names.  The call
/// whose remove succeeds is the one that took the entry; any other loses,
/// and [`remove`] makes sure only one remove of a file can succeed.
pub(crate) fn take(root: &Dir, dir: &str, file: &str) -> io::Result<Option<Vec<u8>>> {
    let Some(dir) = collection(root, dir)? else {
        return Ok(None);
    };
    let Some(claimed) = claim(&dir, file)? else {
        return Ok(None);
    };
    consume(&dir, &claimed, file)
}

/// Renames `file` to a new name of this call's own and returns that name,
/// or `None` when there is no file to take or another call is taking it.
fn claim(dir: &Dir, file: &str) -> io::Result<Option<String>> {
    let claimed = temp_name();
    match dir.rename(file, dir, &claimed) {
        Err(error) if taken(&error, cfg!(windows)) => return Ok(None),
        result => result?,
    }
    Ok(Some(claimed))
}

/// Reads and removes the file this call claimed, and returns what it held,
/// or `None` when another call took it first.
fn consume(dir: &Dir, claimed: &str, file: &str) -> io::Result<Option<Vec<u8>>> {
    let Some(data) = read_claimed(dir, claimed, file)? else {
        return Ok(None);
    };
    Ok(remove_claimed(dir, claimed)?.then_some(data))
}

/// Reads the file this call claimed, or returns `None` when another call
/// took it.
fn read_claimed(dir: &Dir, claimed: &str, file: &str) -> io::Result<Option<Vec<u8>>> {
    match dir.read(claimed) {
        Ok(data) => Ok(Some(data)),
        Err(error) if missing(&error, cfg!(windows)) => Ok(None),
        Err(error) => {
            let _ = dir.rename(claimed, dir, file);
            Err(error)
        }
    }
}

/// Removes the file this call claimed, and returns whether this call was
/// the one that removed it.
fn remove_claimed(dir: &Dir, claimed: &str) -> io::Result<bool> {
    match remove(dir, claimed) {
        Err(error) if taken(&error, cfg!(windows)) => return Ok(false),
        result => result?,
    }
    Ok(true)
}

/// Removes `name`.  A rename on Unix is atomic, so only the call that
/// claimed the file knows a name for it.
#[cfg(not(windows))]
fn remove(dir: &Dir, name: &str) -> io::Result<()> {
    dir.remove_file(name)
}

/// Removes `name` so that, of several calls holding a name for the same
/// file, at most one succeeds.
///
/// `std::fs::remove_file` cannot promise that on Windows: `DeleteFileW`
/// opens the file and then marks it for deletion, and std retries an
/// access-denied delete the same way through a handle it opens by name.
/// Two calls that each hold a handle to one file can both mark it, and
/// both succeed.  This opens the file with delete access and without
/// `FILE_SHARE_DELETE`, so while the handle is open no other handle can
/// rename or delete the file, and the open fails while another handle has
/// delete access.  `FILE_FLAG_DELETE_ON_CLOSE` removes the file when the
/// handle closes, so the one open that succeeds is the one remove.  A file
/// that is already marked for deletion fails the open with access denied.
///
/// A losing delete's rename holds its handle only for one rename, so a
/// sharing violation is retried for up to [`SHARED_RETRIES`] waits of
/// [`SHARED_WAIT`].  `FILE_FLAG_OPEN_REPARSE_POINT` removes a link itself,
/// as `remove_file` does, not the file it leads to.
#[cfg(windows)]
fn remove(dir: &Dir, name: &str) -> io::Result<()> {
    use cap_std::fs::OpenOptionsExt;

    const DELETE: u32 = 0x0001_0000;
    const FILE_SHARE_READ: u32 = 0x1;
    const FILE_SHARE_WRITE: u32 = 0x2;
    const FILE_FLAG_OPEN_REPARSE_POINT: u32 = 0x0020_0000;
    const FILE_FLAG_DELETE_ON_CLOSE: u32 = 0x0400_0000;
    const ERROR_SHARING_VIOLATION: i32 = 32;

    let mut options = OpenOptions::new();
    options
        .access_mode(DELETE)
        .share_mode(FILE_SHARE_READ | FILE_SHARE_WRITE)
        .custom_flags(FILE_FLAG_DELETE_ON_CLOSE | FILE_FLAG_OPEN_REPARSE_POINT);
    let mut waits = 0;
    loop {
        match dir.open_with(name, &options) {
            Err(error)
                if error.raw_os_error() == Some(ERROR_SHARING_VIOLATION)
                    && waits < SHARED_RETRIES =>
            {
                waits += 1;
                std::thread::sleep(SHARED_WAIT);
            }
            result => return result.map(drop),
        }
    }
}

/// How many times [`remove`] waits for another handle to let go of a file
/// before it gives up with the sharing violation.
#[cfg(windows)]
const SHARED_RETRIES: u32 = 1000;

/// How long [`remove`] waits each time.
#[cfg(windows)]
const SHARED_WAIT: std::time::Duration = std::time::Duration::from_millis(1);

const ERROR_ACCESS_DENIED: i32 = 5;
const ERROR_DELETE_PENDING: i32 = 303;

/// Whether a read's `error` means another call renamed or removed the file
/// first: it is not found, or, on Windows, it is being deleted.  Access
/// denied does not count, because Windows also reports reading a
/// directory that way.  `windows` is a parameter so that every platform's
/// tests check the Windows mapping.
fn missing(error: &io::Error, windows: bool) -> bool {
    error.kind() == ErrorKind::NotFound
        || windows && error.raw_os_error() == Some(ERROR_DELETE_PENDING)
}

/// Whether a rename's or a remove's `error` means another call took the
/// file first.  On Windows that includes access denied, which is what
/// renaming or removing a file another handle is deleting returns, and
/// also what a permission denies, which the store cannot tell apart.
fn taken(error: &io::Error, windows: bool) -> bool {
    missing(error, windows) || windows && error.raw_os_error() == Some(ERROR_ACCESS_DENIED)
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
        io,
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

    /// A collection directory holding the file `k.json`.
    fn collection() -> (tempfile::TempDir, Dir) {
        let tmp = tempfile::tempdir().unwrap();
        let dir = Dir::open_ambient_dir(tmp.path(), ambient_authority()).unwrap();
        dir.write("k.json", "{}").unwrap();
        (tmp, dir)
    }

    /// On Windows, a losing delete's rename can open the file by name and
    /// rename it through the handle after the winner has claimed it, so
    /// the file leaves the winner's claimed name.  Here the thief strikes
    /// before the winner reads: the claim is gone, and the delete loses.
    #[test]
    fn a_delete_whose_claim_is_taken_before_it_reads_loses() {
        let (_tmp, dir) = collection();
        let claimed = super::claim(&dir, "k.json").unwrap().unwrap();
        dir.rename(&claimed, &dir, "thief.tmp").unwrap();

        assert_eq!(super::consume(&dir, &claimed, "k.json").unwrap(), None);
        assert!(!dir.exists("k.json"));
    }

    #[test]
    fn a_delete_whose_claim_is_not_taken_wins() {
        let (_tmp, dir) = collection();
        let claimed = super::claim(&dir, "k.json").unwrap().unwrap();

        assert_eq!(
            super::consume(&dir, &claimed, "k.json").unwrap(),
            Some(b"{}".to_vec())
        );
        assert!(!dir.exists(&claimed));
    }

    /// The same, with the thief striking after the read: the remove finds
    /// nothing, and the delete loses to the thief, which removes the file.
    #[test]
    fn a_delete_whose_claim_is_taken_before_it_removes_loses() {
        let (_tmp, dir) = collection();
        let claimed = super::claim(&dir, "k.json").unwrap().unwrap();
        assert!(
            super::read_claimed(&dir, &claimed, "k.json")
                .unwrap()
                .is_some()
        );
        dir.rename(&claimed, &dir, "thief.tmp").unwrap();

        assert!(!super::remove_claimed(&dir, &claimed).unwrap());
    }

    /// A losing delete's rename on Windows holds a handle with delete
    /// access to the claimed file.  While it does, the winner's remove
    /// cannot open the file, so it waits for that handle to close.
    #[cfg(windows)]
    #[test]
    fn a_remove_waits_for_a_handle_with_delete_access() {
        use cap_std::fs::{OpenOptions, OpenOptionsExt};

        let (_tmp, dir) = collection();
        let claimed = super::claim(&dir, "k.json").unwrap().unwrap();
        let thief = dir
            .open_with(&claimed, OpenOptions::new().access_mode(0x0001_0000))
            .unwrap();
        let release = std::thread::spawn(move || {
            std::thread::sleep(Duration::from_millis(50));
            drop(thief);
        });

        assert!(super::remove_claimed(&dir, &claimed).unwrap());
        release.join().unwrap();
        assert!(!dir.exists(&claimed));
    }

    #[test]
    fn a_claim_of_a_missing_file_is_none() {
        let (_tmp, dir) = collection();
        assert_eq!(super::claim(&dir, "missing.json").unwrap(), None);
    }

    /// What each step treats as another call having taken the file, on
    /// Windows and elsewhere.  A read never counts access denied: Windows
    /// also reports reading a directory that way, and a delete must put a
    /// claimed directory back and fail.  A rename or a remove does count
    /// it, for a file another handle is deleting.
    #[rstest]
    #[case::not_found(io::ErrorKind::NotFound.into(), false, true, true)]
    #[case::not_found_on_windows(io::ErrorKind::NotFound.into(), true, true, true)]
    #[case::access_denied(io::Error::from_raw_os_error(5), false, false, false)]
    #[case::access_denied_on_windows(io::Error::from_raw_os_error(5), true, false, true)]
    #[case::delete_pending(io::Error::from_raw_os_error(303), false, false, false)]
    #[case::delete_pending_on_windows(io::Error::from_raw_os_error(303), true, true, true)]
    #[case::other(io::Error::other("disk on fire"), true, false, false)]
    fn which_errors_mean_another_call_took_the_file(
        #[case] error: io::Error,
        #[case] windows: bool,
        #[case] missing: bool,
        #[case] taken: bool,
    ) {
        assert_eq!(
            (
                super::missing(&error, windows),
                super::taken(&error, windows)
            ),
            (missing, taken)
        );
    }
}
