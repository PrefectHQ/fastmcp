//! Errors from building and reading skills.

/// A skill that is not valid.
#[derive(Debug, thiserror::Error)]
#[error("{0}")]
pub struct SkillError(String);
