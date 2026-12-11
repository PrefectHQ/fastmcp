//! The skills that coding assistants read from their own directories, at
//! the locations Python `FastMCP`'s providers for the same assistants use.
//!
//! Each function returns a [`SkillsDirectoryProviderBuilder`] for the
//! assistant's directory, which skips a folder that is not a valid skill,
//! because other tools write to these directories.  A directory that does
//! not exist holds no skills.  Call
//! [`build`](SkillsDirectoryProviderBuilder::build) to read it, and
//! [`reload_on_request`](SkillsDirectoryProviderBuilder::reload_on_request)
//! first to follow edits as you make them.
//!
//! | Function | Directories |
//! | --- | --- |
//! | [`claude`] | `~/.claude/skills` |
//! | [`cursor`] | `~/.cursor/skills` |
//! | [`vscode`], [`copilot`] | `~/.copilot/skills` |
//! | [`codex`] | `/etc/codex/skills`, then `~/.codex/skills` |
//! | [`gemini`] | `~/.gemini/skills` |
//! | [`goose`] | `~/.config/agents/skills` |
//! | [`opencode`] | `~/.config/opencode/skills` |
//!
//! ```no_run
//! use fastmcp::{FastMCP, skills::vendor};
//!
//! # fn main() -> Result<(), Box<dyn std::error::Error>> {
//! let server = FastMCP::new("my skills").skill_source(vendor::claude().build()?);
//! # Ok(())
//! # }
//! ```

use super::{SkillsDirectoryProvider, SkillsDirectoryProviderBuilder};

fn skills_in(roots: &[&str]) -> SkillsDirectoryProviderBuilder {
    SkillsDirectoryProvider::builder(roots.iter().copied()).skip_invalid()
}

/// The skills in `~/.claude/skills`.
pub fn claude() -> SkillsDirectoryProviderBuilder {
    skills_in(&["~/.claude/skills"])
}

/// The skills in `~/.cursor/skills`.
pub fn cursor() -> SkillsDirectoryProviderBuilder {
    skills_in(&["~/.cursor/skills"])
}

/// The skills in `~/.copilot/skills`, where VS Code reads them.
pub fn vscode() -> SkillsDirectoryProviderBuilder {
    skills_in(&["~/.copilot/skills"])
}

/// The skills in `~/.copilot/skills`.
pub fn copilot() -> SkillsDirectoryProviderBuilder {
    skills_in(&["~/.copilot/skills"])
}

/// The skills in `/etc/codex/skills` and then `~/.codex/skills`, so a
/// system skill wins over a user skill at the same path.
pub fn codex() -> SkillsDirectoryProviderBuilder {
    skills_in(&["/etc/codex/skills", "~/.codex/skills"])
}

/// The skills in `~/.gemini/skills`.
pub fn gemini() -> SkillsDirectoryProviderBuilder {
    skills_in(&["~/.gemini/skills"])
}

/// The skills in `~/.config/agents/skills`.
pub fn goose() -> SkillsDirectoryProviderBuilder {
    skills_in(&["~/.config/agents/skills"])
}

/// The skills in `~/.config/opencode/skills`.
pub fn opencode() -> SkillsDirectoryProviderBuilder {
    skills_in(&["~/.config/opencode/skills"])
}

#[cfg(test)]
mod tests {
    use std::path::PathBuf;

    use rstest::rstest;

    use super::{
        SkillsDirectoryProviderBuilder, claude, codex, copilot, cursor, gemini, goose, opencode,
        vscode,
    };

    #[rstest]
    #[case::claude(claude(), &["~/.claude/skills"])]
    #[case::cursor(cursor(), &["~/.cursor/skills"])]
    #[case::vscode(vscode(), &["~/.copilot/skills"])]
    #[case::copilot(copilot(), &["~/.copilot/skills"])]
    #[case::codex(codex(), &["/etc/codex/skills", "~/.codex/skills"])]
    #[case::gemini(gemini(), &["~/.gemini/skills"])]
    #[case::goose(goose(), &["~/.config/agents/skills"])]
    #[case::opencode(opencode(), &["~/.config/opencode/skills"])]
    fn each_assistant_has_the_directories_python_uses(
        #[case] builder: SkillsDirectoryProviderBuilder,
        #[case] roots: &[&str],
    ) {
        let expected: Vec<PathBuf> = roots.iter().map(PathBuf::from).collect();

        assert_eq!(builder.roots(), expected);
    }
}
