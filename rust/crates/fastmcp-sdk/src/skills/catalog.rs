//! The skills a request sees: the server's own and each source's, merged
//! into one set that every answer reads, so that a skill's entry, its
//! resources, its files, and its directories always agree.

use std::{
    collections::{BTreeMap, BTreeSet},
    panic::AssertUnwindSafe,
    sync::{Mutex, PoisonError},
};

use base64::{Engine, engine::general_purpose::STANDARD};
use futures::{FutureExt, future::join_all};

use super::{
    Skill,
    source::{LoadError, Skills, Source, overlaps, validate},
    wire,
};
use crate::{Context, ProtocolError, protocol};

/// Logged when a source fails to load.
const SOURCE_FAILED: &str = "a skill source failed, so its skills are left out";

/// Logged when a source's skill is at the path of an earlier skill.
const SHADOWED: &str = "an earlier skill serves this path, so this skill is left out";

/// What was wrong with a source or a skill the last time a catalog was
/// built.
#[derive(Debug, PartialEq, Eq, PartialOrd, Ord)]
enum Problem {
    Failed(String),
    Shadowed(String),
}

/// The problems already logged, so that a problem that lasts is logged once
/// and not for every request.
#[derive(Debug, Default)]
pub(crate) struct Reported(Mutex<BTreeSet<Problem>>);

impl Reported {
    fn log(&self, problems: Vec<Problem>) {
        let mut known = self.0.lock().unwrap_or_else(PoisonError::into_inner);
        for problem in &problems {
            if !known.contains(problem) {
                match problem {
                    Problem::Failed(error) => tracing::error!(error, "{SOURCE_FAILED}"),
                    Problem::Shadowed(path) => tracing::warn!(path, "{SHADOWED}"),
                }
            }
        }
        *known = problems.into_iter().collect();
    }
}

/// The skills of `source`, with a panic in its loader reported as a load
/// error, so that one source cannot fail every request that reads skills.
async fn load(source: &Source, ctx: Context) -> Result<Skills, LoadError> {
    let loading = AssertUnwindSafe(async { source.0.skills(ctx).await });
    loading
        .catch_unwind()
        .await
        .unwrap_or_else(|_| Err("the source panicked".into()))
}

/// The MIME type of a manifest.
const MANIFEST_MIME_TYPE: &str = "application/json";

/// The MIME type of a child of a directory that is itself a directory.
const DIRECTORY_MIME_TYPE: &str = "inode/directory";

/// Every skill a request can see, by the path it is served at.
#[derive(Debug, Default)]
pub(crate) struct Catalog {
    skills: Skills,
    failures: Vec<String>,
}

impl Catalog {
    /// The skills of the server itself, by name.
    pub(crate) fn of(own: &[Skill]) -> Catalog {
        let skills = own
            .iter()
            .map(|skill| (skill.name().to_owned(), skill.clone()));
        Catalog {
            skills: skills.collect(),
            failures: Vec::new(),
        }
    }

    /// The server's own skills, then each source's, in that order.  The
    /// first skill at a path wins, as a whole: a later source's skill at
    /// the same path, or inside or around it, is left out with its files,
    /// so a skill's entry describes the files a read returns.  A source
    /// that fails or panics, or returns paths that break the rules, is
    /// logged and left out.  A problem is logged when it first appears and
    /// again only after it has gone and come back, because the catalog is
    /// built for every request.
    pub(crate) async fn build(
        own: &[Skill],
        sources: &[Source],
        ctx: &Context,
        reported: &Reported,
    ) -> Catalog {
        let mut catalog = Catalog::of(own);
        if sources.is_empty() {
            return catalog;
        }
        let mut loading = ctx.clone();
        loading.source_catalog = Some(std::sync::Arc::new(Catalog::of(own)));
        let loaded = join_all(sources.iter().map(|source| load(source, loading.clone()))).await;
        let mut problems = Vec::new();
        for result in loaded {
            let checked = result.and_then(|skills| {
                validate(&skills)?;
                Ok(skills)
            });
            match checked {
                Ok(skills) => problems.extend(catalog.claim(skills)),
                Err(error) => {
                    catalog.failures.push(error.to_string());
                    problems.push(Problem::Failed(error.to_string()));
                }
            }
        }
        reported.log(problems);
        catalog
    }

    /// This catalog without the skills that have a file the caller of
    /// `ctx` may not read, as the middleware's access checks decide.  A
    /// caller sees such a skill nowhere, as if it were not served.
    pub(crate) async fn readable(&self, ctx: &Context) -> Catalog {
        let mut visible = Skills::new();
        'skill: for (path, skill) in &self.skills {
            for resource in resources(path, skill) {
                if !ctx
                    .server()
                    .visibility()
                    .allows(crate::auth::Component::Resource(&resource))
                    || !crate::middleware::may_read(ctx, &resource.uri).await
                {
                    continue 'skill;
                }
            }
            visible.insert(path.clone(), skill.clone());
        }
        Catalog {
            skills: visible,
            failures: self.failures.clone(),
        }
    }

    /// Adds the skills whose paths nothing earlier holds, and returns the
    /// problem for each that is left out.
    fn claim(&mut self, skills: Skills) -> Vec<Problem> {
        let mut shadowed = Vec::new();
        for (path, skill) in skills {
            if overlaps(&path, &self.skills) {
                shadowed.push(Problem::Shadowed(path));
            } else {
                self.skills.insert(path, skill);
            }
        }
        shadowed
    }

    /// The error for a request that names something no skill serves, when
    /// a source failed, because the thing may be in what failed.
    pub(crate) fn failure(&self, ctx: &Context) -> Option<ProtocolError> {
        if self.failures.is_empty() {
            return None;
        }
        Some(ProtocolError::internal(if ctx.mask_error_details() {
            "a skill source failed".to_owned()
        } else {
            format!("a skill source failed: {}", self.failures.join("; "))
        }))
    }

    /// Every skill, by the path it is served at.
    pub(crate) fn skills(&self) -> &Skills {
        &self.skills
    }

    /// Every skill's entry, sorted by URI as the Python port sorts them.
    pub(crate) fn entries(&self) -> Vec<protocol::Skill> {
        let mut entries: Vec<_> = self
            .skills
            .iter()
            .map(|(path, skill)| skill.entry_at(path))
            .collect();
        entries.sort_by(|a, b| a.uri.cmp(&b.uri));
        entries
    }

    /// The entry of the skill whose `SKILL.md` is at `uri`.
    pub(crate) fn entry(&self, uri: &str) -> Option<protocol::Skill> {
        let entries = self.entries();
        entries.into_iter().find(|entry| entry.uri == uri)
    }

    /// Each skill's files, then its `_manifest`, as the Python port lists
    /// them.
    pub(crate) fn resources(&self) -> Vec<protocol::Resource> {
        let skills = self.skills.iter();
        skills
            .flat_map(|(path, skill)| resources(path, skill))
            .collect()
    }

    /// Whether a skill serves `uri`, as one of its files or its manifest.
    pub(crate) fn serves(&self, uri: &str) -> bool {
        self.resource(uri).is_some()
    }

    /// The canonical definition for a file or manifest. Access checks
    /// need the listed spelling even when the request used another one.
    pub(crate) fn resource(&self, uri: &str) -> Option<protocol::Resource> {
        let decoded = wire::unquote(uri.strip_prefix("skill://")?)?;
        let (path, skill, file) = self.locate(&decoded)?;
        (file == "_manifest" || skill.files().contains_key(file))
            .then(|| resource(path, skill, file))
    }

    /// The file or manifest at `uri`, or `None` when no skill serves it.
    pub(crate) fn read(&self, uri: &str) -> Option<protocol::ReadResourceResult> {
        Some(protocol::ReadResourceResult::new(vec![self.contents(uri)?]))
    }

    /// The decoded URI names a skill folder followed by a file in it.
    fn locate<'a>(&self, decoded: &'a str) -> Option<(&'a str, &Skill, &'a str)> {
        decoded.match_indices('/').find_map(|(index, _)| {
            let path = &decoded[..index];
            Some((path, self.skills.get(path)?, &decoded[index + 1..]))
        })
    }

    fn contents(&self, uri: &str) -> Option<protocol::ResourceContents> {
        let decoded = wire::unquote(uri.strip_prefix("skill://")?)?;
        let (_, skill, file) = self.locate(&decoded)?;
        if file == "_manifest" {
            return Some(text(
                uri,
                MANIFEST_MIME_TYPE,
                wire::manifest(skill.name(), skill.files()),
            ));
        }
        let content = skill.files().get(file)?;
        Some(file_contents(uri, wire::mime_type(file), content))
    }

    /// The direct children of the directory at `uri`, in URI order, in the
    /// namespace the catalog serves: a skill's folder and every folder
    /// below it, and the folders on the way to it when its path has more
    /// than one segment.  A directory URI has no trailing slash, such as
    /// `skill://review/references`.
    pub(crate) fn read_directory(
        &self,
        uri: &str,
        ctx: &Context,
    ) -> Result<Vec<protocol::Resource>, ProtocolError> {
        let directory = segments(uri)?;
        let mut children: BTreeMap<String, protocol::Resource> = BTreeMap::new();
        for (path, skill) in &self.skills {
            let prefix: Vec<&str> = path.split('/').collect();
            let files = skill
                .files()
                .keys()
                .map(String::as_str)
                .chain(["_manifest"]);
            for file in files {
                let full: Vec<&str> = prefix.iter().copied().chain(file.split('/')).collect();
                let inside = full.iter().zip(&directory).all(|(a, b)| a == b);
                if full.len() <= directory.len() || !inside {
                    continue;
                }
                let name = full[directory.len()];
                let child_uri = format!(
                    "skill://{}",
                    wire::quote(&full[..=directory.len()].join("/"))
                );
                let child = if full.len() == directory.len() + 1 {
                    file_child(&child_uri, name, file, skill)
                } else {
                    protocol::Resource::new(child_uri.clone(), name)
                        .with_mime_type(DIRECTORY_MIME_TYPE)
                };
                children.insert(child_uri, child);
            }
        }
        if children.is_empty() {
            // The directory may be in what a failed source would serve.
            return Err(self.failure(ctx).unwrap_or_else(|| {
                ProtocolError::invalid_params(format!("unknown directory: {uri}"))
            }));
        }
        Ok(children.into_values().collect())
    }
}

/// A file of `skill` as a child of its directory.
fn file_child(uri: &str, name: &str, file: &str, skill: &Skill) -> protocol::Resource {
    match file {
        "SKILL.md" => protocol::Resource::new(uri, name)
            .with_mime_type(wire::mime_type(file))
            .with_description(skill.description()),
        "_manifest" => protocol::Resource::new(uri, name).with_mime_type(MANIFEST_MIME_TYPE),
        _ => protocol::Resource::new(uri, name).with_mime_type(wire::mime_type(file)),
    }
}

/// The decoded segments of a directory URI.  The whole path is decoded
/// before it is split, so an encoded slash separates segments as it does
/// when a file's URI is matched.
fn segments(uri: &str) -> Result<Vec<String>, ProtocolError> {
    let invalid =
        |why: &str| ProtocolError::invalid_params(format!("invalid directory URI {uri:?}: {why}"));
    let rest = uri
        .strip_prefix("skill://")
        .filter(|rest| !rest.is_empty() && !rest.contains(['?', '#']))
        .ok_or_else(|| invalid("it must be a skill:// URI without a query or fragment"))?;
    if rest.ends_with('/') {
        return Err(invalid("it must not have a trailing slash"));
    }
    let decoded = wire::unquote(rest).ok_or_else(|| invalid("it is not valid UTF-8"))?;
    let segments: Vec<String> = decoded.split('/').map(str::to_owned).collect();
    if segments
        .iter()
        .any(|s| matches!(s.as_str(), "" | "." | ".."))
    {
        return Err(invalid("it has an empty or relative segment"));
    }
    Ok(segments)
}

/// The resources of one skill served at `path`: each file, then the
/// manifest.
fn resources(path: &str, skill: &Skill) -> Vec<protocol::Resource> {
    skill
        .files()
        .keys()
        .map(String::as_str)
        .chain(["_manifest"])
        .map(|file| resource(path, skill, file))
        .collect()
}

fn resource(path: &str, skill: &Skill, file: &str) -> protocol::Resource {
    let name = format!("{path}/{file}");
    let resource = file_child(&wire::file_uri(path, file), &name, file, skill);
    match file {
        "_manifest" => resource.with_description(format!("File listing for {}", skill.name())),
        _ => resource,
    }
}

/// A skill file is text when its MIME type is `text/*` and its bytes are
/// UTF-8, and a blob otherwise, as the Python port sends it.
fn file_contents(uri: &str, mime_type: &str, content: &[u8]) -> protocol::ResourceContents {
    match std::str::from_utf8(content) {
        Ok(content) if mime_type.starts_with("text/") => text(uri, mime_type, content.to_owned()),
        _ => protocol::ResourceContents::BlobResourceContents {
            uri: uri.to_owned(),
            mime_type: Some(mime_type.to_owned()),
            blob: STANDARD.encode(content),
            meta: None,
        },
    }
}

fn text(uri: &str, mime_type: &str, text: String) -> protocol::ResourceContents {
    protocol::ResourceContents::TextResourceContents {
        uri: uri.to_owned(),
        mime_type: Some(mime_type.to_owned()),
        text,
        meta: None,
    }
}

#[cfg(test)]
mod tests;
