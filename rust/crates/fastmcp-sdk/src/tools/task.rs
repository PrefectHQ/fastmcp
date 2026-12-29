//! Whether a tool's calls run as background tasks, the port of Python
//! `FastMCP`'s `TaskConfig`.
//!
//! The configuration is a declaration only.  The engine that runs the
//! tasks is the `io.modelcontextprotocol/tasks` extension in the
//! `fastmcp-sdk-tasks` crate, and serving fails when a server has a tool
//! that runs as a task and no such extension.

use std::time::Duration;

/// When a tool's calls run as background tasks.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Hash)]
#[non_exhaustive]
pub enum TaskMode {
    /// Every call runs at once.  It is the default.
    #[default]
    Forbidden,
    /// A call runs as a task when the client declared the tasks extension
    /// on it, and at once otherwise.
    Optional,
    /// Every call runs as a task, and a client that did not declare the
    /// tasks extension is refused.
    Required,
}

impl TaskMode {
    /// The mode as Python `FastMCP` names it: `forbidden`, `optional`, or
    /// `required`.
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Forbidden => "forbidden",
            Self::Optional => "optional",
            Self::Required => "required",
        }
    }
}

/// How a tool's calls run as background tasks: its [`TaskMode`], and how
/// often the client is asked to poll a task.
///
/// `true` converts to [`TaskConfig::optional`] and `false` to
/// [`TaskConfig::forbidden`], as Python's `task=True` does, so
/// `#[tool(task)]` and `Tool::task(true)` make a tool's calls optional
/// tasks.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct TaskConfig {
    mode: TaskMode,
    poll_interval: Duration,
}

impl TaskConfig {
    /// The poll interval a task reports, unless its tool sets another: 5
    /// seconds, as in Python `FastMCP`.
    pub const DEFAULT_POLL_INTERVAL: Duration = Duration::from_secs(5);

    /// A tool whose calls never run as tasks.
    pub fn forbidden() -> Self {
        Self::from(TaskMode::Forbidden)
    }

    /// A tool whose calls run as tasks when the client asks.
    pub fn optional() -> Self {
        Self::from(TaskMode::Optional)
    }

    /// A tool whose calls always run as tasks.
    pub fn required() -> Self {
        Self::from(TaskMode::Required)
    }

    /// Asks clients to poll the tool's tasks every `interval`, which they
    /// read as `pollIntervalMs`.
    #[must_use]
    pub fn poll_interval(mut self, interval: Duration) -> Self {
        self.poll_interval = interval;
        self
    }

    /// The mode.
    pub fn mode(&self) -> TaskMode {
        self.mode
    }

    /// How often a client should poll the tool's tasks.
    pub fn interval(&self) -> Duration {
        self.poll_interval
    }

    /// Whether the tool's calls can run as tasks: its mode is optional or
    /// required.
    pub fn supports_tasks(&self) -> bool {
        self.mode != TaskMode::Forbidden
    }
}

impl Default for TaskConfig {
    fn default() -> Self {
        Self::forbidden()
    }
}

impl From<TaskMode> for TaskConfig {
    fn from(mode: TaskMode) -> Self {
        Self {
            mode,
            poll_interval: Self::DEFAULT_POLL_INTERVAL,
        }
    }
}

impl From<bool> for TaskConfig {
    fn from(task: bool) -> Self {
        if task {
            Self::optional()
        } else {
            Self::forbidden()
        }
    }
}

#[cfg(test)]
mod tests {
    use std::time::Duration;

    use rstest::rstest;

    use super::{TaskConfig, TaskMode};

    #[rstest]
    #[case(TaskConfig::from(true), TaskMode::Optional, true)]
    #[case(TaskConfig::from(false), TaskMode::Forbidden, false)]
    #[case(TaskConfig::required(), TaskMode::Required, true)]
    #[case(TaskConfig::default(), TaskMode::Forbidden, false)]
    fn a_config_has_a_mode(
        #[case] config: TaskConfig,
        #[case] mode: TaskMode,
        #[case] supports: bool,
    ) {
        assert_eq!((config.mode(), config.supports_tasks()), (mode, supports));
    }

    #[rstest]
    #[case(TaskMode::Forbidden, "forbidden")]
    #[case(TaskMode::Optional, "optional")]
    #[case(TaskMode::Required, "required")]
    fn a_mode_has_python_s_name(#[case] mode: TaskMode, #[case] name: &str) {
        assert_eq!(mode.as_str(), name);
    }

    #[test]
    fn the_poll_interval_defaults_to_five_seconds() {
        let custom = TaskConfig::optional().poll_interval(Duration::from_secs(1));
        assert_eq!(
            (TaskConfig::optional().interval(), custom.interval()),
            (Duration::from_secs(5), Duration::from_secs(1))
        );
    }
}
