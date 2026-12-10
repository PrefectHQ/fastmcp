//! Skills, served under the MCP skills extension.

mod error;
mod serve;

pub use error::SkillError;
pub(crate) use serve::Registry;
