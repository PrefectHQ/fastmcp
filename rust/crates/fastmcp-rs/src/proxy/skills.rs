use super::{ProxyProvider, forward, lists::caller};
use crate::{
    Context,
    client::{
        Client,
        skills::{checked_files, file_bytes, matching},
    },
    protocol as p,
    skills::{Limits, LoadError, Skill, SkillSource, Skills, wire},
};
use std::{
    collections::BTreeMap,
    sync::{Arc, Mutex},
};

#[derive(Debug, Default)]
pub(super) struct Files(Mutex<Option<Arc<Catalog>>>);

#[derive(Debug)]
struct Catalog {
    caller: [u8; 32],
    skills: BTreeMap<String, (p::Skill, Skill)>,
}

const MAX_BYTES: u64 = 64 * 1024 * 1024;
const MAX_SKILLS: usize = 1000;

impl SkillSource for ProxyProvider {
    async fn skills(&self, ctx: Context) -> Result<Skills, LoadError> {
        let lists = &self.inner.lists;
        let entries = self
            .list(&lists.skills, &ctx)
            .await
            .map_err(|error| error.to_string())?;
        tokio::time::timeout(
            super::LIST_TIMEOUT,
            self.load_skills(&ctx, entries, MAX_BYTES),
        )
        .await?
    }
}

impl ProxyProvider {
    async fn load_skills(
        &self,
        ctx: &Context,
        entries: Vec<p::Skill>,
        mut remaining: u64,
    ) -> Result<Skills, LoadError> {
        let lists = &self.inner.lists;
        let key = caller(ctx);
        let previous = lists
            .files
            .0
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .clone();
        let previous = previous.filter(|saved| saved.caller == key);
        let mut next = Catalog {
            caller: key,
            skills: BTreeMap::new(),
        };
        for entry in entries.into_iter().take(MAX_SKILLS) {
            let Some(path) = path(&entry) else {
                continue;
            };
            let cached = previous.as_ref().and_then(|saved| saved.skills.get(&path));
            let skill = if let Some((old, skill)) = cached
                && *old == entry
            {
                let size = skill
                    .files()
                    .values()
                    .map(|bytes| bytes.len() as u64)
                    .sum::<u64>();
                let Some(left) = remaining.checked_sub(size) else {
                    break;
                };
                remaining = left;
                skill.clone()
            } else {
                let client = self.client(ctx).await.map_err(|error| error.to_string())?;
                let Ok(skill) = read(&client, ctx, &entry, &mut remaining).await else {
                    continue;
                };
                skill
            };
            next.skills.insert(path, (entry, skill));
        }
        let skills = next
            .skills
            .iter()
            .map(|(key, (_, skill))| (key.clone(), skill.clone()))
            .collect();
        *lists
            .files
            .0
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(Arc::new(next));
        Ok(skills)
    }
}

fn path(entry: &p::Skill) -> Option<String> {
    entry.validate().ok()?;
    let path = entry
        .uri
        .strip_prefix("skill://")?
        .strip_suffix("/SKILL.md")?;
    wire::unquote(path)
}

async fn read(
    client: &Client,
    ctx: &Context,
    entry: &p::Skill,
    remaining: &mut u64,
) -> Result<Skill, LoadError> {
    let mut contents = BTreeMap::new();
    let limits = Limits {
        bytes: (*remaining).min(Limits::DEFAULT.bytes),
        ..Limits::DEFAULT
    };
    let files = checked_files(&entry.uri, entry, limits)?;
    for (path, resource) in files {
        *remaining -= resource.size;
        let params = p::ReadResourceRequestParams::new(resource.uri.clone());
        let request = p::ClientRequest::ReadResourceRequest(p::ReadResourceRequest::new(params));
        let result = forward::send(client, ctx, request)
            .await
            .map_err(|error| error.to_string())?;
        let bytes = file_bytes(&resource.uri, skill_contents(result)?)?;
        // A dishonest size must not leave the next entry a larger budget.
        *remaining = remaining.saturating_sub((bytes.len() as u64).saturating_sub(resource.size));
        resource.verify(&bytes)?;
        contents.insert(path, bytes);
    }
    Ok(matching(Skill::from_files(contents)?, entry)?)
}

fn skill_contents(result: p::ServerResult) -> Result<Vec<p::ResourceContents>, LoadError> {
    match result {
        p::ServerResult::ReadResourceResult(read) => Ok(read.contents),
        _ => Err("Expected a skill file".into()),
    }
}

#[cfg(test)]
mod tests {
    use super::{ProxyProvider, Skill, SkillSource, p};
    use crate::{FastMCP, client::Client, proxy::tests::context};

    #[tokio::test]
    async fn invalid_and_missing_entries_do_not_displace_good_skills() {
        let good = Skill::new("good", "Good", "ok").unwrap();
        let backend = FastMCP::new("one").skill(good.clone());
        let proxy = ProxyProvider::new(Client::connect(&backend).await.unwrap());
        let missing = Skill::new("missing", "Missing", "no").unwrap();
        let entries = vec![
            good.entry_at("wrong"),
            missing.entry_at("missing"),
            good.entry_at("good"),
        ];
        let loaded = proxy.load_skills(&context(), entries, 1024).await.unwrap();
        let second = proxy.skills(context()).await.unwrap();
        assert_eq!(second.keys().collect::<Vec<_>>(), ["good"]);
        assert_eq!(loaded.keys().collect::<Vec<_>>(), ["good"]);
        let limited = proxy
            .load_skills(&context(), vec![good.entry_at("good")], 1)
            .await
            .unwrap();
        assert_eq!(limited.len(), 0);
    }

    #[tokio::test]
    async fn a_backend_can_stop_between_listing_and_fetching_the_files() {
        let missing = ProxyProvider::new(std::process::Command::new("nonexistent-fastmcp-program"));
        let entry = Skill::new("read", "Read", "ok").unwrap().entry_at("read");
        assert!(
            missing
                .load_skills(&context(), vec![entry], 1024)
                .await
                .is_err()
        );
    }

    #[test]
    fn a_skill_file_cannot_request_extra_input() {
        assert!(super::skill_contents(p::ServerResult::empty(())).is_err());
    }
}
