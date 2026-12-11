//! A mounted server's skills, served by its parent's skills extension, as
//! Go's mount forwards them.

use std::{borrow::Cow, collections::HashSet};

use serde::Deserialize;
use serde_json::json;

use super::mount::masked_for_parent;
use crate::{
    Context, FastMCP,
    context::Incoming,
    middleware::{self, Subject},
    server::dispatch::ExtensionRequest,
    skills::{LoadError, SkillSource, request_catalog, wire},
};

/// The skills of a mounted server, each at its path in `namespace`: the
/// skill at `triage` is at `ns/triage`, so its files are at
/// `skill://ns/triage/...`.
pub(super) struct MountedSkills {
    pub(super) child: FastMCP,
    pub(super) namespace: Option<String>,
}

impl SkillSource for MountedSkills {
    /// The skills the child lists to a client: its whole catalog, less any
    /// that its middleware leaves out of `skills/list`.
    async fn skills(&self, ctx: Context) -> Result<crate::skills::Skills, LoadError> {
        let child = self.child.handle();
        let child_ctx = ctx.for_server(&child, Incoming::method("skills/list"))?;
        let listed = listed(&self.child, &child_ctx).await?;
        let catalog = request_catalog(&child_ctx).await;
        let skills = catalog.into_skills().into_iter();
        let skills = skills.filter(|(path, _)| listed.contains(&wire::file_uri(path, "SKILL.md")));
        Ok(skills
            .map(|(path, skill)| (self.path(&path), skill))
            .collect())
    }
}

impl MountedSkills {
    fn path(&self, path: &str) -> String {
        match &self.namespace {
            Some(namespace) => format!("{namespace}/{path}"),
            None => path.to_owned(),
        }
    }
}

/// One page of `skills/list`.
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Page {
    skills: Vec<Listed>,
    next_cursor: Option<String>,
}

#[derive(Deserialize)]
struct Listed {
    uri: String,
}

/// The URI of every skill `child` lists through its middleware, across
/// every page.  A failure leaves the child masked as the child masks it.
async fn listed(child: &FastMCP, ctx: &Context) -> Result<HashSet<String>, LoadError> {
    let mask = ctx.mask_error_details();
    let mut uris = HashSet::new();
    let mut cursor = None;
    loop {
        let request = ExtensionRequest {
            method: Cow::Borrowed("skills/list"),
            params: cursor.map(|cursor: String| json!({ "cursor": cursor })),
        };
        let page = middleware::run(&child.handle(), request, ctx.clone()).await;
        let page = page.map_err(|error| masked_for_parent(error, mask, Subject::Request, ""));
        let page: Page = serde_json::from_value(page.map_err(|error| error.to_string())?.0)?;
        uris.extend(page.skills.into_iter().map(|skill| skill.uri));
        let Some(next) = page.next_cursor else {
            return Ok(uris);
        };
        cursor = Some(next);
    }
}
