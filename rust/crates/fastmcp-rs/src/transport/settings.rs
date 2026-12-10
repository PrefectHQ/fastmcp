//! Settings read from code and the environment.

/// A setting that could not be read.
#[derive(Debug, thiserror::Error)]
#[error("{0}")]
pub struct SettingsError(String);
