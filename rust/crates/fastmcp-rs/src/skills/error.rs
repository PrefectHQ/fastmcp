//! Errors from building and reading skills.

/// A skill that is not valid, or that could not be read.
#[derive(Debug, thiserror::Error, PartialEq, Eq)]
#[error("{0}")]
pub struct SkillError(String);

impl SkillError {
    pub(crate) fn new(message: impl Into<String>) -> Self {
        Self(message.into())
    }
}

impl From<crate::protocol::SkillIntegrityError> for SkillError {
    fn from(error: crate::protocol::SkillIntegrityError) -> Self {
        Self(error.to_string())
    }
}

impl From<std::io::Error> for SkillError {
    fn from(error: std::io::Error) -> Self {
        Self(error.to_string())
    }
}

#[cfg(test)]
mod tests {
    use super::SkillError;

    #[test]
    fn an_io_error_keeps_its_message() {
        let error = SkillError::from(std::io::Error::other("disk on fire"));

        assert_eq!(error.to_string(), "disk on fire");
    }
}
