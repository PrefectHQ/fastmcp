//! Helpers the tests of the skills modules share.

use std::{fs, path::Path};

use crate::{FastMCP, client::Client, server::logs::Logs};

/// Records the events on this thread, like `Logs::capture`, after
/// installing a process-wide subscriber once.  With only a thread's own
/// subscriber registered, tracing decides a callsite's interest on whichever
/// thread reaches the callsite first, and a test thread that has no
/// subscriber can leave the callsite disabled for the one that has.
pub(super) fn capture_logs() -> (Logs, tracing::subscriber::DefaultGuard) {
    static GLOBAL: std::sync::Once = std::sync::Once::new();
    GLOBAL.call_once(|| drop(tracing::subscriber::set_global_default(Logs::default())));
    Logs::capture()
}

/// Writes the folder `root/<dir>` with a `SKILL.md` for the skill `name`,
/// and each of `files` beside it.
pub(super) fn write_skill(root: &Path, dir: &str, name: &str, files: &[(&str, &str)]) {
    let folder = root.join(dir);
    fs::create_dir_all(&folder).unwrap();
    let skill_md = format!("---\nname: {name}\ndescription: The {name} skill.\n---\nBody\n");
    fs::write(folder.join("SKILL.md"), skill_md).unwrap();
    for (file, content) in files {
        let path = folder.join(file);
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        fs::write(path, content).unwrap();
    }
}

pub(super) async fn connect(mcp: &FastMCP) -> Client {
    Client::connect(mcp).await.unwrap()
}

/// The URIs and MIME types of the children of the directory at `uri`.
pub(super) async fn directory(client: &Client, uri: &str) -> Vec<(String, String)> {
    let children = client.read_directory(uri).await.unwrap();
    children
        .into_iter()
        .map(|r| (r.uri.clone(), r.mime_type.clone().unwrap_or_default()))
        .collect()
}
