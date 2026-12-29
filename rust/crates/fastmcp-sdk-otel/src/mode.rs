//! What the telemetry records, Python `FastMCP`'s `telemetry_mode`.

use std::{fmt, str::FromStr};

/// The environment variable that sets the [`Mode`], as it does for Python
/// `FastMCP`: `native`, `propagation_only`, or `off`.
pub const MODE_ENV: &str = "FASTMCP_TELEMETRY_MODE";

/// What [`Telemetry`](crate::Telemetry) records.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Mode {
    /// Records fastmcp's spans and propagates trace context.  The default.
    #[default]
    Native,
    /// Records none of fastmcp's spans, and a client still sends the trace
    /// context of the span current when it calls, so the server's spans of
    /// other instrumentation join the caller's trace.  Use it when other
    /// instrumentation records the MCP spans.
    ///
    /// A server continues the request's trace by storing its context with
    /// the request's span in `tracing_subscriber`'s `Registry`, so it needs
    /// a subscriber built on `tracing_subscriber::registry()`, as
    /// `tracing_subscriber::fmt()` and `registry().with(..)` are.  Under
    /// any other subscriber the server does not continue the trace, and
    /// nothing reports it.
    PropagationOnly,
    /// Records none of fastmcp's spans, and reads and writes no trace
    /// context in `_meta`.
    Off,
}

impl Mode {
    /// The mode [`MODE_ENV`] names, or [`Mode::Native`] when it is unset or
    /// empty.
    ///
    /// # Errors
    ///
    /// Returns [`ModeError`] when the variable holds anything but a mode.
    pub fn from_env() -> Result<Self, ModeError> {
        Self::from_value(std::env::var(MODE_ENV).ok().as_deref())
    }

    fn from_value(value: Option<&str>) -> Result<Self, ModeError> {
        match value {
            None | Some("") => Ok(Self::Native),
            Some(value) => value.parse(),
        }
    }
}

impl FromStr for Mode {
    type Err = ModeError;

    fn from_str(value: &str) -> Result<Self, ModeError> {
        match value {
            "native" => Ok(Self::Native),
            "propagation_only" => Ok(Self::PropagationOnly),
            "off" => Ok(Self::Off),
            other => Err(ModeError(other.to_owned())),
        }
    }
}

impl fmt::Display for Mode {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(match self {
            Self::Native => "native",
            Self::PropagationOnly => "propagation_only",
            Self::Off => "off",
        })
    }
}

/// A value of [`MODE_ENV`] that names no [`Mode`].
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
#[error("{MODE_ENV} is {0:?}, not native, propagation_only, or off")]
pub struct ModeError(String);

#[cfg(test)]
mod tests {
    use super::{Mode, ModeError};

    #[test]
    fn a_value_names_a_mode() {
        let cases = [
            (None, Ok(Mode::Native)),
            (Some(""), Ok(Mode::Native)),
            (Some("native"), Ok(Mode::Native)),
            (Some("propagation_only"), Ok(Mode::PropagationOnly)),
            (Some("off"), Ok(Mode::Off)),
            (Some("bogus"), Err(ModeError("bogus".to_owned()))),
        ];

        let parsed: Vec<_> = cases
            .iter()
            .map(|(value, _)| Mode::from_value(*value))
            .collect();

        assert_eq!(parsed, cases.map(|(_, want)| want));
    }

    #[test]
    fn a_mode_displays_as_its_value_and_an_error_names_the_variable() {
        let shown = [Mode::Native, Mode::PropagationOnly, Mode::Off].map(|m| m.to_string());

        assert_eq!(
            (shown, ModeError("bogus".to_owned()).to_string()),
            (
                ["native", "propagation_only", "off"].map(str::to_owned),
                "FASTMCP_TELEMETRY_MODE is \"bogus\", not native, propagation_only, or off"
                    .to_owned()
            )
        );
    }
}
