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
    fs::TryLockError,
    io::{self, ErrorKind, Read, Write},
    path::Path,
    thread,
    time::{Duration, Instant, SystemTime},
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
    let dir = create_collection(root, dir)?;
    let temp = temp_name();
    let result = write_temp(&dir, &temp, data).and_then(|()| {
        let _lock = put_lock(root)?;
        dir.rename(&temp, &dir, file)
    });
    if result.is_err() {
        let _ = dir.remove_file(&temp);
    }
    result
}

/// The collection directory `name`, created with permission 0700 on Unix
/// if it does not exist.
fn create_collection(root: &Dir, name: &str) -> io::Result<Dir> {
    #[cfg_attr(not(unix), expect(unused_mut, reason = "only Unix sets a mode"))]
    let mut builder = DirBuilder::new();
    #[cfg(unix)]
    cap_std::fs::DirBuilderExt::mode(&mut builder, 0o700);
    match root.create_dir_with(name, &builder) {
        Err(error) if error.kind() == ErrorKind::AlreadyExists => {}
        result => result?,
    }
    root.open_dir(name)
}

/// Writes `data` to the new file `temp` and syncs it, so that renaming or
/// linking it to a key's name shows a reader the whole entry, never part of
/// it.
fn write_temp(dir: &Dir, temp: &str, data: &[u8]) -> io::Result<()> {
    let mut options = OpenOptions::new();
    options.write(true).create_new(true);
    #[cfg(unix)]
    cap_std::fs::OpenOptionsExt::mode(&mut options, 0o600);
    let mut out = dir.open_with(temp, &options)?;
    out.write_all(data)?;
    out.sync_all()
}

/// The outcome of an atomic conditional write.
#[derive(Debug, PartialEq, Eq)]
pub(crate) enum ConditionalPut {
    /// It stored the entry.
    Stored,
    /// The entry did not meet the condition.
    Skipped,
    /// A file that does not hold an entry document was there, for this
    /// reason.
    Unreadable(String),
}

/// Writes `data` to `file` in collection `dir` unless an entry that has
/// not expired at `now` is there.
///
/// It holds a filesystem lock through the expired-entry inspection,
/// replacement, and hard link. Without that lock, a caller can claim a
/// newly linked live entry while removing the expired one, temporarily
/// leaving the key empty for another caller to link its entry as well.
/// The lock is in the root, so independent store instances sharing a file
/// tree use the same lock even when they operate on different collections.
pub(crate) fn put_if_absent(
    root: &Dir,
    dir: &str,
    file: &str,
    data: &[u8],
    now: SystemTime,
) -> io::Result<ConditionalPut> {
    let dir = create_collection(root, dir)?;
    let temp = temp_name();
    let result = write_temp(&dir, &temp, data).and_then(|()| {
        let _lock = put_lock(root)?;
        link(&dir, &temp, file, now)
    });
    let _ = dir.remove_file(&temp);
    result
}

/// A delete and a replacement share the lock, so a write that started
/// before deletion cannot reinstall the old entry.
pub(crate) fn put_if_present(
    root: &Dir,
    dir: &str,
    file: &str,
    data: &[u8],
    clock: &dyn fastmcp::store::Clock,
) -> io::Result<ConditionalPut> {
    let Some(dir) = collection(root, dir)? else {
        return Ok(ConditionalPut::Skipped);
    };
    let temp = temp_name();
    let result = write_temp(&dir, &temp, data).and_then(|()| {
        let _lock = put_lock(root)?;
        match existing(&dir, file, clock.now())? {
            Existing::Live => dir
                .rename(&temp, &dir, file)
                .map(|()| ConditionalPut::Stored),
            Existing::Unreadable(reason) => Ok(ConditionalPut::Unreadable(reason)),
            Existing::Replaceable(_) => Ok(ConditionalPut::Skipped),
        }
    });
    if !matches!(result, Ok(ConditionalPut::Stored)) {
        let _ = dir.remove_file(&temp);
    }
    result
}

/// A root-wide lock is separate from every Python-compatible collection
/// name and is never culled. Holding the same open file across replacement,
/// claim, and cull prevents a cull from removing a newly written entry.
fn put_lock(root: &Dir) -> io::Result<std::fs::File> {
    const WAIT_LIMIT: Duration = Duration::from_secs(30);
    put_lock_with_limit(root, WAIT_LIMIT)
}

fn put_lock_with_limit(root: &Dir, wait_limit: Duration) -> io::Result<std::fs::File> {
    const LOCK_FILE: &str = ".fastmcp-put-if-absent.lock";

    let mut options = OpenOptions::new();
    options.read(true).write(true).create(true);
    #[cfg(unix)]
    cap_std::fs::OpenOptionsExt::mode(&mut options, 0o600);
    let lock = root.open_with(LOCK_FILE, &options)?.into_std();
    acquire_put_lock(
        &lock,
        wait_limit,
        &mut std::fs::File::try_lock,
        &wait_for_put_lock,
    )
    .map(|()| lock)
}

fn wait_for_put_lock() {
    const RETRY_WAIT: Duration = Duration::from_millis(5);
    thread::sleep(RETRY_WAIT);
}

/// Waits a bounded time for the lock. The attempt and wait actions are
/// explicit so failures and contention can be checked without elapsed-time
/// sleeps in tests.
fn acquire_put_lock(
    lock: &std::fs::File,
    wait_limit: Duration,
    attempt: &mut dyn FnMut(&std::fs::File) -> Result<(), TryLockError>,
    wait: &dyn Fn(),
) -> io::Result<()> {
    let start = Instant::now();
    loop {
        match attempt(lock) {
            Ok(()) => return Ok(()),
            Err(TryLockError::WouldBlock) if start.elapsed() < wait_limit => {
                wait();
            }
            Err(TryLockError::WouldBlock) => {
                return Err(io::Error::new(
                    ErrorKind::TimedOut,
                    "file store put lock timed out",
                ));
            }
            Err(TryLockError::Error(error)) => return Err(error),
        }
    }
}

/// Links `temp` to `file` until it is linked or a live entry is there.
fn link(dir: &Dir, temp: &str, file: &str, now: SystemTime) -> io::Result<ConditionalPut> {
    loop {
        match dir.hard_link(temp, dir, file) {
            Err(error) if error.kind() == ErrorKind::AlreadyExists => {}
            result => return result.map(|()| ConditionalPut::Stored),
        }
        match existing(dir, file, now)? {
            Existing::Live => return Ok(ConditionalPut::Skipped),
            Existing::Unreadable(reason) => return Ok(ConditionalPut::Unreadable(reason)),
            Existing::Replaceable(read) => replace_expired(dir, file, read.as_ref())?,
        }
    }
}

/// What is under a key's name.
enum Existing {
    Live,
    /// A file that does not hold an entry document, and why.
    Unreadable(String),
    /// An entry that has expired, in this open file, or nothing, when
    /// another call removed the file first.
    Replaceable(Option<Handle>),
}

/// Reads `file`, and reports what it holds at `now`.
fn existing(dir: &Dir, file: &str, now: SystemTime) -> io::Result<Existing> {
    let mut open = match dir.open(file) {
        Err(error) if missing(&error, cfg!(windows)) => return Ok(Existing::Replaceable(None)),
        result => result?,
    };
    let mut data = Vec::new();
    open.read_to_end(&mut data)?;
    Ok(match Entry::from_document(&data) {
        Err(reason) => Existing::Unreadable(reason),
        Ok(entry) if entry.is_expired(now) => {
            Existing::Replaceable(Some(Handle::from_file(open.into_std())?))
        }
        Ok(_) => Existing::Live,
    })
}

/// Takes `file` away if it is still the expired file `read`, and links it
/// back if it is another one.  With no `read`, the file is already gone.
fn replace_expired(dir: &Dir, file: &str, read: Option<&Handle>) -> io::Result<()> {
    let Some(read) = read else {
        return Ok(());
    };
    let Some(claimed) = claim(dir, file)? else {
        return Ok(());
    };
    if is_same(dir, &claimed, read)? == Some(false) {
        restore(dir, &claimed, file)?;
    }
    remove_claimed(dir, &claimed).map(drop)
}

/// Whether the file `name` is the open file `read`, or `None` when another
/// call took `name` first.
fn is_same(dir: &Dir, name: &str, read: &Handle) -> io::Result<Option<bool>> {
    match dir.open(name) {
        Err(error) if missing(&error, cfg!(windows)) => Ok(None),
        result => Ok(Some(Handle::from_file(result?.into_std())? == *read)),
    }
}

/// Links the claimed file back to `file`, unless another call has put a
/// file there since.
fn restore(dir: &Dir, claimed: &str, file: &str) -> io::Result<()> {
    match dir.hard_link(claimed, dir, file) {
        Err(error) if error.kind() == ErrorKind::AlreadyExists => Ok(()),
        result => result,
    }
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
    let _lock = put_lock(root)?;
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
                thread::sleep(SHARED_WAIT);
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
const SHARED_WAIT: Duration = Duration::from_millis(1);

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
        let _ = cull_collection(root, entry, now);
    }
    Ok(())
}

fn cull_collection(root: &Dir, entry: io::Result<DirEntry>, now: SystemTime) -> io::Result<()> {
    let entry = entry?;
    if entry.file_type()?.is_dir() {
        let dir = entry.open_dir()?;
        for file in dir.entries()? {
            let _ = cull_file(root, &dir, file, now);
        }
    }
    Ok(())
}

/// Removes the file `entry` names if it is a regular `*.json` file holding
/// an entry that has expired at `now`, and the name still leads to the
/// file it read.
fn cull_file(
    root: &Dir,
    dir: &Dir,
    entry: io::Result<DirEntry>,
    now: SystemTime,
) -> io::Result<()> {
    let entry = entry?;
    let name = entry.file_name();
    let json = Path::new(&name).extension() == Some(OsStr::new("json"));
    if json
        && entry.file_type()?.is_file()
        && let Some(read) = read_expired(dir, &name, now)?
    {
        remove_if_same(root, dir, &name, read)?;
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
fn remove_if_same(root: &Dir, dir: &Dir, name: &OsStr, read: Handle) -> io::Result<()> {
    let _lock = put_lock(root)?;
    if read == Handle::from_file(dir.open(name)?.into_std())? {
        #[cfg(test)]
        tests::after_cull_compare();
        dir.remove_file(name)?;
    }
    // Windows keeps a removed name occupied until every open handle closes.
    drop(read);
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
        cell::RefCell,
        ffi::OsStr,
        fs::TryLockError,
        io,
        sync::{Arc, Barrier},
        time::{Duration, SystemTime},
    };

    use cap_std::{ambient_authority, fs::Dir};
    use fastmcp::store::{Entry, Ttl};
    use rstest::rstest;
    use serde_json::Map;

    thread_local! {
        static AFTER_CULL_COMPARE: RefCell<Option<Box<dyn FnOnce()>>> = RefCell::new(None);
    }

    pub(super) fn after_cull_compare() {
        AFTER_CULL_COMPARE.with(|hook| {
            if let Some(hook) = hook.borrow_mut().take() {
                hook();
            }
        });
    }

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
        super::remove_if_same(&dir, &dir, name, read).unwrap();

        assert_eq!(dir.exists("k.json"), kept);
    }

    #[test]
    fn cull_does_not_remove_a_replay_claim_created_after_its_comparison() {
        let tmp = tempfile::tempdir().unwrap();
        let root = Dir::open_ambient_dir(tmp.path(), ambient_authority()).unwrap();
        let other_root = Dir::open_ambient_dir(tmp.path(), ambient_authority()).unwrap();
        root.create_dir("jtis").unwrap();
        let dir = root.open_dir("jtis").unwrap();
        let now = SystemTime::now();
        let old = Entry::new(
            Map::new(),
            Ttl::After(Duration::from_secs(1)),
            now - Duration::from_secs(2),
        )
        .unwrap();
        let live = Entry::new(Map::new(), Ttl::Never, now).unwrap();
        dir.write("k.json", old.to_document()).unwrap();
        let read = super::read_expired(&dir, OsStr::new("k.json"), now)
            .unwrap()
            .unwrap();
        drop(super::put_lock(&root).unwrap());
        let lock_file = other_root
            .open(".fastmcp-put-if-absent.lock")
            .unwrap()
            .into_std();
        let document = live.to_document();
        let (handle_tx, handle_rx) = std::sync::mpsc::channel();

        AFTER_CULL_COMPARE.with(|hook| {
            *hook.borrow_mut() = Some(Box::new(move || {
                assert!(matches!(
                    lock_file.try_lock(),
                    Err(TryLockError::WouldBlock)
                ));
                let handle = std::thread::spawn(move || {
                    super::put_if_absent(&other_root, "jtis", "k.json", document.as_bytes(), now)
                        .unwrap()
                });
                handle_tx.send(handle).unwrap();
            }));
        });
        super::remove_if_same(&root, &dir, OsStr::new("k.json"), read).unwrap();

        assert_eq!(
            handle_rx.recv().unwrap().join().unwrap(),
            super::ConditionalPut::Stored
        );
        assert!(dir.exists("k.json"), "cull removed the fresh replay claim");
        assert_eq!(
            super::put_if_absent(&root, "jtis", "k.json", live.to_document().as_bytes(), now)
                .unwrap(),
            super::ConditionalPut::Skipped
        );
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

    /// A collection directory holding `k.json`, an entry that expired a
    /// second ago, and the time it is now.
    fn expired_collection() -> (tempfile::TempDir, Dir, SystemTime) {
        let tmp = tempfile::tempdir().unwrap();
        let dir = Dir::open_ambient_dir(tmp.path(), ambient_authority()).unwrap();
        let now = SystemTime::now();
        let ttl = Ttl::After(Duration::from_secs(1));
        let entry = Entry::new(Map::new(), ttl, now - Duration::from_secs(2)).unwrap();
        dir.write("k.json", entry.to_document()).unwrap();
        (tmp, dir, now)
    }

    fn read_expired_handle(dir: &Dir, now: SystemTime) -> same_file::Handle {
        super::read_expired(dir, OsStr::new("k.json"), now)
            .unwrap()
            .unwrap()
    }

    /// Another call replaces the expired entry with its own after this one
    /// read it.  The claim takes the new file, which is not the one this
    /// call read, so it goes back under the key.
    #[test]
    fn replacing_an_expired_entry_puts_back_a_file_another_call_linked() {
        let (_tmp, dir, now) = expired_collection();
        let read = read_expired_handle(&dir, now);
        dir.write("new.tmp", "{\"theirs\": true}").unwrap();
        dir.rename("new.tmp", &dir, "k.json").unwrap();

        super::replace_expired(&dir, "k.json", Some(&read)).unwrap();

        assert_eq!(dir.read_to_string("k.json").unwrap(), "{\"theirs\": true}");
        assert_eq!(dir.entries().unwrap().count(), 1);
    }

    #[test]
    fn replacing_an_expired_entry_removes_the_file_it_read() {
        let (_tmp, dir, now) = expired_collection();
        let read = read_expired_handle(&dir, now);

        super::replace_expired(&dir, "k.json", Some(&read)).unwrap();
        // Windows finishes deleting a file only after its last open handle closes.
        drop(read);

        assert_eq!(dir.entries().unwrap().count(), 0);
    }

    #[test]
    fn replacing_an_expired_entry_another_call_took_does_nothing() {
        let (_tmp, dir, now) = expired_collection();
        let read = read_expired_handle(&dir, now);
        dir.remove_file("k.json").unwrap();

        super::replace_expired(&dir, "k.json", Some(&read)).unwrap();

        assert_eq!(dir.entries().unwrap().count(), 0);
    }

    #[test]
    fn put_if_absent_preserves_an_unreadable_entry() {
        let tmp = tempfile::tempdir().unwrap();
        let root = Dir::open_ambient_dir(tmp.path(), ambient_authority()).unwrap();
        root.create_dir("jtis").unwrap();
        root.write("jtis/k.json", "invalid").unwrap();
        let now = SystemTime::now();
        let entry = Entry::new(Map::new(), Ttl::Never, now).unwrap();

        let result =
            super::put_if_absent(&root, "jtis", "k.json", entry.to_document().as_bytes(), now)
                .unwrap();

        assert!(matches!(result, super::ConditionalPut::Unreadable(_)));
        assert_eq!(root.read_to_string("jtis/k.json").unwrap(), "invalid");
    }

    #[test]
    fn a_file_another_call_removed_is_replaceable_with_nothing_to_replace() {
        let (_tmp, dir, now) = expired_collection();
        dir.remove_file("k.json").unwrap();
        let existing = super::existing(&dir, "k.json", now).unwrap();
        assert!(matches!(existing, super::Existing::Replaceable(None)));
        super::replace_expired(&dir, "k.json", None).unwrap();
    }

    /// On Windows a losing call can move a claimed file away from its
    /// claimed name; the comparison then has nothing to compare.
    #[test]
    fn a_claimed_file_another_call_took_is_not_compared() {
        let (_tmp, dir, now) = expired_collection();
        let read = read_expired_handle(&dir, now);
        assert_eq!(super::is_same(&dir, "gone.tmp", &read).unwrap(), None);
    }

    /// A third call can link its own entry while a live one this call
    /// claimed by mistake is away from the key; that entry stays.
    #[test]
    fn a_restore_leaves_a_file_another_call_linked() {
        let (_tmp, dir) = collection();
        dir.write("claimed.tmp", "{\"mine\": true}").unwrap();

        super::restore(&dir, "claimed.tmp", "k.json").unwrap();

        assert_eq!(dir.read_to_string("k.json").unwrap(), "{}");
    }

    /// Independent directory handles use the same lock, and concurrent
    /// create-only writes over an expired entry have one winner.
    #[test]
    fn replacing_an_expired_entry_cannot_let_two_puts_win() {
        let tmp = tempfile::tempdir().unwrap();
        let root = Dir::open_ambient_dir(tmp.path(), ambient_authority()).unwrap();
        let other_root = Dir::open_ambient_dir(tmp.path(), ambient_authority()).unwrap();
        root.create_dir("c").unwrap();
        let dir = root.open_dir("c").unwrap();
        let now = SystemTime::now();
        let expired = Entry::new(
            Map::new(),
            Ttl::After(Duration::from_secs(1)),
            now - Duration::from_secs(2),
        )
        .unwrap();
        let live = Entry::new(Map::new(), Ttl::Never, now).unwrap();
        dir.write("k.json", expired.to_document()).unwrap();

        let held = super::put_lock(&root).unwrap();
        let independent = other_root
            .open(".fastmcp-put-if-absent.lock")
            .unwrap()
            .into_std();
        assert!(matches!(
            independent.try_lock(),
            Err(TryLockError::WouldBlock)
        ));
        drop(held);

        let start = Arc::new(Barrier::new(2));
        let document = live.to_document();
        let (first, second) = std::thread::scope(|scope| {
            let first_start = start.clone();
            let first_root = &root;
            let second_root = &other_root;
            let data = document.as_bytes();
            let first = scope.spawn(move || {
                first_start.wait();
                super::put_if_absent(first_root, "c", "k.json", data, now).unwrap()
            });
            let second = scope.spawn(move || {
                start.wait();
                super::put_if_absent(second_root, "c", "k.json", data, now).unwrap()
            });
            (first.join().unwrap(), second.join().unwrap())
        });

        assert_ne!(first, second);
        assert!(matches!(
            first,
            super::ConditionalPut::Stored | super::ConditionalPut::Skipped
        ));
        assert!(matches!(
            second,
            super::ConditionalPut::Stored | super::ConditionalPut::Skipped
        ));
    }

    #[test]
    fn a_busy_put_lock_times_out() {
        let (_tmp, dir) = collection();
        let file = dir.open("k.json").unwrap().into_std();

        let error = super::acquire_put_lock(
            &file,
            Duration::ZERO,
            &mut |_| Err(TryLockError::WouldBlock),
            &std::thread::yield_now,
        )
        .unwrap_err();

        assert_eq!(error.kind(), io::ErrorKind::TimedOut);
        assert_eq!(error.to_string(), "file store put lock timed out");
    }

    #[test]
    fn a_root_put_lock_times_out_while_another_root_holds_it() {
        let tmp = tempfile::tempdir().unwrap();
        let root = Dir::open_ambient_dir(tmp.path(), ambient_authority()).unwrap();
        let other_root = Dir::open_ambient_dir(tmp.path(), ambient_authority()).unwrap();
        let held = super::put_lock(&root).unwrap();

        let error = super::put_lock_with_limit(&other_root, Duration::ZERO).unwrap_err();

        assert_eq!(error.kind(), io::ErrorKind::TimedOut);
        drop(held);
        assert!(super::put_lock_with_limit(&other_root, Duration::ZERO).is_ok());
    }

    #[test]
    fn a_put_lock_io_error_reaches_the_caller() {
        let (_tmp, dir) = collection();
        let file = dir.open("k.json").unwrap().into_std();

        let error = super::acquire_put_lock(
            &file,
            Duration::ZERO,
            &mut |_| Err(TryLockError::Error(io::ErrorKind::PermissionDenied.into())),
            &std::thread::yield_now,
        )
        .unwrap_err();

        assert_eq!(error.kind(), io::ErrorKind::PermissionDenied);
    }

    #[test]
    fn a_put_lock_retries_contention() {
        let (_tmp, dir) = collection();
        let file = dir.open("k.json").unwrap().into_std();
        let mut attempts = [Err(TryLockError::WouldBlock), Ok(())].into_iter();

        let acquired = super::acquire_put_lock(
            &file,
            Duration::from_secs(1),
            &mut |_| attempts.next().unwrap(),
            &super::wait_for_put_lock,
        );

        assert!(acquired.is_ok());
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
