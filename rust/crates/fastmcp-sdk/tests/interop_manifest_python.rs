//! A fastmcp-sdk server's manifest equals the output of Python `FastMCP`'s
//! `fastmcp inspect --format fastmcp` for the same server, field for field.
//! The Python side is `interop/manifest_python.py`, run with
//! `uv run --script`, which installs the `fastmcp` version pinned in the
//! script.  The test is ignored because it needs uv and network access;
//! `just interop` runs it.
//!
//! Only `environment` differs, because it names the implementation that made
//! the manifest, so the test checks that it names this crate and compares
//! the rest as it is, lists in order.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::{process::Stdio, time::Duration};

use fastmcp::{
    Context, FastMCP,
    auth::require_scopes,
    prompts::{Arguments, Prompt},
    protocol::{Annotations, Icon},
    resources::Resource,
    skills::Skill,
    tools::{Json, Tool},
};
use schemars::{JsonSchema, Schema, SchemaGenerator, json_schema};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use tokio::process::Command;

const SCRIPT: &str = concat!(
    env!("CARGO_MANIFEST_DIR"),
    "/../../interop/manifest_python.py"
);

/// The groups of `manifest_python.py`, all of which this test turns on.
const GROUPS: [&str; 3] = ["metadata", "mount", "auth"];

fn icon(src: &str) -> Icon {
    serde_json::from_value(json!({ "src": src })).unwrap()
}

/// Python's schema for an `int`, which has no `format`.
fn integer(_: &mut SchemaGenerator) -> Schema {
    json_schema!({ "type": "integer" })
}

fn two() -> i64 {
    2
}

#[derive(Deserialize, JsonSchema)]
struct AddArgs {
    #[schemars(schema_with = "integer")]
    a: i64,
    #[serde(default = "two")]
    #[schemars(schema_with = "integer", default = "two")]
    b: i64,
}

#[derive(Serialize, JsonSchema)]
#[serde(deny_unknown_fields)]
struct Sum {
    #[schemars(schema_with = "integer")]
    total: i64,
}

#[derive(Deserialize, JsonSchema)]
struct NoArgs {}

#[derive(Deserialize, JsonSchema)]
struct PingArgs {
    message: String,
}

#[derive(Serialize, JsonSchema)]
#[serde(deny_unknown_fields)]
struct Pong {
    reply: String,
}

/// The server that `manifest_python.py` builds, in Rust.
fn server() -> FastMCP {
    let add = Tool::new("add", |_, args: AddArgs| async move {
        Json(Sum {
            total: args.a + args.b,
        })
    })
    .description("Add two numbers.")
    .title("Add")
    .tags(["math"])
    .read_only(true)
    .idempotent(false)
    .open_world(false)
    .icons([icon("https://example.test/add.png")])
    .meta(json!({ "cost": 1 }));
    let purge = Tool::new("purge", |_, _: NoArgs| async {
        Json(Pong {
            reply: "gone".to_owned(),
        })
    })
    .description("Delete everything.")
    .auth(require_scopes(["admin"]));
    let noop = Tool::new("noop", |_, _: NoArgs| async {
        Json(Pong {
            reply: String::new(),
        })
    });
    let ping = Tool::new("ping", |_, args: PingArgs| async move {
        Json(Pong {
            reply: args.message,
        })
    });
    let config = Resource::new("data://config", |_, _| async { "{}" })
        .unwrap()
        .name("config")
        .description("The configuration.")
        .mime_type("application/json")
        .title("Config")
        .tags(["settings"])
        .icons([icon("https://example.test/config.png")])
        .annotations(annotations(
            json!({ "audience": ["user"], "priority": 0.5 }),
        ))
        .meta(json!({ "owner": "ops" }).as_object().cloned().unwrap());
    let least = Resource::new("data://least", |_, _| async { "" })
        .unwrap()
        .name("least")
        .annotations(annotations(json!({ "priority": 0.0 })));
    let city = Resource::new("data://cities/{city}", |_, params| async move {
        params.get("city").unwrap_or_default().to_owned()
    })
    .unwrap()
    .name("city")
    .description("One city.")
    .mime_type("text/plain");
    let brief = Prompt::new("brief", |_, _| async { "" })
        .description("Brief a city.")
        .title("Brief")
        .tags(["writing"])
        .meta(json!({ "tone": "dry" }).as_object().cloned().unwrap())
        .argument::<String>("city", None)
        .argument::<Option<String>>("days", None);
    let review = Skill::from_files([
        (
            "SKILL.md",
            "---\nname: review\ndescription: Review code.\n---\nRead it.\n",
        ),
        ("ref/guide.md", "Use tests.\n"),
    ])
    .unwrap();
    // The skills come after the mount, as the Python script adds them.
    FastMCP::new("Manifest Server")
        .instructions("Check the forecast before you plan.")
        .version("2.0.1")
        .website_url("https://example.test/docs")
        .icons([serde_json::from_value(json!({
            "src": "https://example.test/server.png",
            "mimeType": "image/png",
            "sizes": ["48x48"],
        }))
        .unwrap()])
        .tools([add, noop, purge, ping])
        .resources([config, city, least])
        .prompt(brief)
        .mount(&weather(), Some("weather"))
        .skill(review)
}

fn annotations(fields: Value) -> Annotations {
    serde_json::from_value(fields).unwrap()
}

/// The server that `manifest_python.py` mounts as `weather`.
fn weather() -> FastMCP {
    let forecast = Tool::new("forecast", |_, args: CityArgs| async move {
        Json(Pong { reply: args.city })
    })
    .tags(["sky"]);
    let cities = Resource::new("data://cities", |_, _| async { "London" })
        .unwrap()
        .name("cities");
    let weather_city = Resource::new("data://cities/{city}", |_, params| async move {
        params.get("city").unwrap_or_default().to_owned()
    })
    .unwrap()
    .name("weather_city");
    let outlook = Prompt::new("outlook", |_: Context, _: Arguments| async { "" })
        .argument::<String>("city", None);
    FastMCP::new("weather")
        .tool(forecast)
        .resources([cities, weather_city])
        .prompt(outlook)
}

#[derive(Deserialize, JsonSchema)]
struct CityArgs {
    city: String,
}

/// Python's manifest for the groups in `GROUPS`.
async fn python() -> Value {
    let mut command = Command::new("uv");
    command
        .args(["run", "--quiet", "--script", SCRIPT])
        .args(GROUPS)
        .stderr(Stdio::inherit())
        .kill_on_drop(true);
    // The first run installs Python's fastmcp.
    let run = tokio::time::timeout(Duration::from_secs(180), command.output());
    let output = run.await.unwrap().unwrap();
    assert!(output.status.success(), "{}", output.status);
    serde_json::from_slice(&output.stdout).unwrap()
}

#[tokio::test]
#[ignore = "needs uv and network access; run with `just interop`"]
async fn the_manifest_equals_pythons_inspect_output() {
    let mut mine = server().manifest().await.unwrap().to_value().unwrap();
    let mut theirs = python().await;

    let environment = mine["environment"].take();
    theirs["environment"].take();
    assert_eq!(environment["fastmcp"], fastmcp::version());
    assert!(environment["mcp"].is_string(), "{environment}");
    assert_eq!(
        mine,
        theirs,
        "{}",
        serde_json::to_string_pretty(&mine).unwrap()
    );
}
