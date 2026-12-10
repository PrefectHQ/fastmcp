//! Reading a tool's arguments from a request.

use schemars::JsonSchema;
use serde::de::DeserializeOwned;

use crate::{protocol::JsonObject, tools::ToolError};

/// A type that a tool can take as an argument: one that serde can
/// deserialize and schemars can describe.
#[diagnostic::on_unimplemented(
    message = "`{Self}` cannot be a tool argument",
    note = "derive serde::Deserialize and schemars::JsonSchema (schemars 1.x) for it"
)]
pub trait ToolArgument: DeserializeOwned + JsonSchema {}

impl<T: DeserializeOwned + JsonSchema> ToolArgument for T {}

/// The request's arguments as `A`.  A mismatch is a tool error, so the
/// model sees what was wrong and can retry.
pub(crate) fn parse<A: DeserializeOwned>(arguments: JsonObject) -> Result<A, ToolError> {
    serde_json::from_value(arguments.into()).map_err(|error| ToolError::new(invalid(&error)))
}

fn invalid(error: &serde_json::Error) -> String {
    format!("invalid arguments: {error}")
}
