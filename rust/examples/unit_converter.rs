//! A server with one tool that converts lengths between units.
//!
//! Run it over stdio with
//! `cargo run -p fastmcp-sdk-examples --example unit_converter`, or over HTTP
//! with `FASTMCP_TRANSPORT=http` set.  `docs/quickstart.md` walks through
//! this file.

use fastmcp::{FastMCP, Json, tool, tools, tools::ToolError};
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};

/// A unit of length.
#[derive(Clone, Copy, Debug, PartialEq, Deserialize, Serialize, JsonSchema)]
#[serde(rename_all = "lowercase")]
enum Unit {
    Mm,
    Cm,
    M,
    Km,
    In,
    Ft,
    Mi,
}

impl Unit {
    /// The length of one of this unit, in metres.
    fn metres(self) -> f64 {
        match self {
            Unit::Mm => 0.001,
            Unit::Cm => 0.01,
            Unit::M => 1.0,
            Unit::Km => 1000.0,
            Unit::In => 0.0254,
            Unit::Ft => 0.3048,
            Unit::Mi => 1609.344,
        }
    }
}

/// A length in a unit.
#[derive(Debug, PartialEq, Deserialize, Serialize, JsonSchema)]
struct Length {
    value: f64,
    unit: Unit,
}

/// Convert a length from one unit to another.
#[tool(read_only)]
fn convert_length(
    /// The length to convert.
    value: f64,
    /// The unit of `value`.
    from: Unit,
    /// The unit to convert to.
    to: Unit,
) -> Result<Json<Length>, ToolError> {
    let converted = value * from.metres() / to.metres();
    // Rounding to nine significant digits makes 2 ft exactly 24 in, not the
    // 24.000000000000004 that f64 arithmetic gives.
    let rounded = format!("{converted:.8e}").parse()?;
    Ok(Json(Length {
        value: rounded,
        unit: to,
    }))
}

fn server() -> FastMCP {
    FastMCP::new("Unit converter")
        .instructions("Convert lengths between metric and imperial units.")
        .tools(tools![convert_length])
}

#[tokio::main]
async fn main() -> Result<(), fastmcp::Error> {
    server().run().await
}

#[cfg(test)]
mod tests {
    use fastmcp::client::{Client, ClientError};
    use serde_json::json;

    use super::{Length, Unit, server};

    async fn convert(value: f64, from: &str, to: &str) -> Result<Length, ClientError> {
        let client = Client::connect(&server()).await?;
        let arguments = json!({ "value": value, "from": from, "to": to });
        let result = client.call_tool("convert_length", arguments).await;
        client.close().await?;
        result?.data()
    }

    #[tokio::test]
    async fn miles_to_kilometres() -> Result<(), ClientError> {
        let length = convert(1.0, "mi", "km").await?;

        assert_eq!(
            length,
            Length {
                value: 1.609_344,
                unit: Unit::Km
            }
        );
        Ok(())
    }

    #[tokio::test]
    async fn feet_to_inches_rounds_away_float_error() -> Result<(), ClientError> {
        let length = convert(2.0, "ft", "in").await?;

        assert_eq!(
            length,
            Length {
                value: 24.0,
                unit: Unit::In
            }
        );
        Ok(())
    }

    #[tokio::test]
    async fn an_unknown_unit_is_a_tool_error() {
        let error = convert(1.0, "cubit", "m").await.err();

        assert!(matches!(error, Some(ClientError::Tool(_))));
    }
}
