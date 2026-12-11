use rmcp::model::{Implementation, ProtocolVersion};
use rstest::rstest;
use serde_json::{Value, json};

use super::{
    Icon, IconTheme, Input, InputFormat, KeyValueInput, Repository, SCHEMA_URL, ServerCard,
    ServerCardConfig,
};

fn card(overrides: &Value) -> ServerCard {
    let mut card = json!({
        "$schema": SCHEMA_URL,
        "name": "com.example/weather",
        "version": "1.2.3",
        "description": "Forecasts.",
    });
    card.as_object_mut()
        .unwrap()
        .extend(overrides.as_object().unwrap().clone());
    serde_json::from_value(card).unwrap()
}

macro_rules! example {
    ($kind:literal, $name:literal) => {
        include_str!(concat!("examples/", $kind, "/", $name, ".json"))
    };
}

#[rstest]
#[case::minimal(example!("valid", "minimal"))]
#[case::templated_remote(example!("valid", "templated-remote"))]
#[case::extensions_info(example!("valid", "remote-extensions-info"))]
fn the_spec_examples_round_trip_and_validate(#[case] text: &str) {
    let expected: Value = serde_json::from_str(text).unwrap();
    let card: ServerCard = serde_json::from_value(expected.clone()).unwrap();

    assert_eq!(
        (card.validate(), serde_json::to_value(&card).unwrap()),
        (Ok(()), expected)
    );
}

#[rstest]
#[case::bad_name(example!("invalid", "bad-name-pattern"))]
#[case::date_versioned_schema(example!("invalid", "date-versioned-schema"))]
#[case::wrong_schema_name(example!("invalid", "wrong-schema-name"))]
fn the_spec_examples_that_break_a_constraint_fail_validation(#[case] text: &str) {
    let card: ServerCard = serde_json::from_str(text).unwrap();

    assert!(card.validate().is_err());
}

#[rstest]
#[case::missing_name(example!("invalid", "missing-name"))]
#[case::missing_schema(example!("invalid", "missing-schema"))]
#[case::extension_info_not_an_object(example!("invalid", "non-object-extension-info"))]
fn the_spec_examples_with_the_wrong_shape_do_not_parse(#[case] text: &str) {
    assert!(serde_json::from_str::<ServerCard>(text).is_err());
}

#[rstest]
#[case::valid(json!({}), None)]
#[case::name_without_a_slash(json!({"name": "weather"}), Some("name"))]
#[case::name_with_two_slashes(json!({"name": "a/b/c"}), Some("name"))]
#[case::name_with_a_space(json!({"name": "com.example/the weather"}), Some("name"))]
#[case::name_with_an_empty_side(json!({"name": "com.example/"}), Some("name"))]
#[case::name_too_long(json!({"name": format!("a/{}", "b".repeat(200))}), Some("name"))]
#[case::empty_description(json!({"description": ""}), Some("description"))]
#[case::long_description(json!({"description": "x".repeat(101)}), Some("description"))]
#[case::empty_title(json!({"title": ""}), Some("title"))]
#[case::caret_range(json!({"version": "^1.2.3"}), Some("version"))]
#[case::wildcard_range(json!({"version": "1.*"}), Some("version"))]
#[case::x_range(json!({"version": "1.x"}), Some("version"))]
#[case::spaced_range(json!({"version": ">= 1.0"}), Some("version"))]
#[case::empty_version(json!({"version": ""}), Some("version"))]
#[case::prerelease(json!({"version": "2.1.0-alpha"}), None)]
#[case::bad_website(json!({"websiteUrl": "not a uri"}), Some("websiteUrl"))]
#[case::repository_without_source(
    json!({"repository": {"url": "https://github.com/a/b", "source": ""}}),
    Some("repository.source")
)]
#[case::repository_url(
    json!({"repository": {"url": "nope", "source": "github"}}),
    Some("repository.url")
)]
#[case::icon_without_a_uri(json!({"icons": [{"src": "icon.png"}]}), Some("icons.src"))]
#[case::relative_remote(
    json!({"remotes": [{"type": "streamable-http", "url": "/mcp"}]}),
    Some("remotes.url")
)]
#[case::bare_scheme_remote(
    json!({"remotes": [{"type": "streamable-http", "url": "https://"}]}),
    Some("remotes.url")
)]
#[case::remote_with_a_space(
    json!({"remotes": [{"type": "sse", "url": "https://a.example/m cp"}]}),
    Some("remotes.url")
)]
#[case::templated_remote(
    json!({"remotes": [{"type": "sse", "url": "{base}/mcp"}]}),
    None
)]
#[case::bad_placeholder(
    json!({"remotes": [{"type": "sse", "url": "{1base}/mcp"}]}),
    Some("remotes.url")
)]
#[case::unclosed_placeholder(
    json!({"remotes": [{"type": "sse", "url": "{base/mcp"}]}),
    Some("remotes.url")
)]
#[case::unnamed_header(
    json!({"remotes": [{"type": "sse", "url": "https://a.example", "headers": [{"name": ""}]}]}),
    Some("remotes.headers.name")
)]
#[case::unprefixed_extension(
    json!({"remotes": [{"type": "sse", "url": "https://a.example", "extensionsInfo": {"events": {}}}]}),
    Some("remotes.extensionsInfo")
)]
fn validation_names_the_field_that_breaks_a_constraint(
    #[case] overrides: Value,
    #[case] field: Option<&str>,
) {
    let result = card(&overrides).validate();

    assert_eq!(
        result.err().map(|e| e.field().to_owned()),
        field.map(str::to_owned)
    );
}

#[test]
fn a_wrong_schema_is_named() {
    let mut card = card(&json!({}));
    card.schema = "https://example.com/other.json".into();

    assert_eq!(card.validate().unwrap_err().field(), "$schema");
}

#[test]
fn an_error_says_which_field_and_why() {
    let error = card(&json!({"name": "weather"})).validate().unwrap_err();

    assert_eq!(
        error.to_string(),
        "server card name: it must be a namespace, a slash, and a name, such as com.example/weather"
    );
}

fn full_config() -> ServerCardConfig {
    let mut info = serde_json::Map::new();
    info.insert("signingKey".into(), json!("abc"));
    ServerCardConfig::new("com.example/weather", "Forecasts.")
        .title("Weather")
        .website_url("https://example.com")
        .repository(Repository {
            url: "https://github.com/example/weather".into(),
            source: "github".into(),
            ..Repository::default()
        })
        .icon(Icon {
            src: "https://example.com/i.png".into(),
            theme: Some(IconTheme::Dark),
            ..Icon::default()
        })
        .url("{base}/mcp")
        .variable(
            "base",
            Input {
                format: Some(InputFormat::String),
                default: Some("https://example.com".into()),
                ..Input::default()
            },
        )
        .header(KeyValueInput {
            name: "X-Region".into(),
            ..KeyValueInput::default()
        })
        .extension_info("io.modelcontextprotocol/events", info)
        .meta("com.example/owner", "weather-team")
}

#[test]
fn a_full_configuration_makes_the_whole_card() {
    let server = Implementation::new("weather", "1.2.3");
    let card = full_config().card(
        &server,
        &[ProtocolVersion::V_2026_07_28],
        "http://ignored/mcp",
    );

    assert_eq!(
        serde_json::to_value(&card).unwrap(),
        json!({
            "$schema": SCHEMA_URL,
            "name": "com.example/weather",
            "version": "1.2.3",
            "description": "Forecasts.",
            "title": "Weather",
            "websiteUrl": "https://example.com",
            "repository": {"url": "https://github.com/example/weather", "source": "github"},
            "icons": [{"src": "https://example.com/i.png", "theme": "dark"}],
            "remotes": [{
                "type": "streamable-http",
                "url": "{base}/mcp",
                "headers": [{"name": "X-Region"}],
                "variables": {"base": {"format": "string", "default": "https://example.com"}},
                "supportedProtocolVersions": ["2026-07-28"],
                "extensionsInfo": {"io.modelcontextprotocol/events": {"signingKey": "abc"}},
            }],
            "_meta": {"com.example/owner": "weather-team"},
        })
    );
}

#[test]
fn a_bare_configuration_makes_the_smallest_card_around_the_request_url() {
    let server = Implementation::new("weather", "1.2.3");
    let config = ServerCardConfig::new("com.example/weather", "Forecasts.");

    let card = config.card(&server, &[ProtocolVersion::V_2026_07_28], "http://h/mcp");

    assert_eq!(
        serde_json::to_value(&card).unwrap()["remotes"],
        json!([{
            "type": "streamable-http",
            "url": "http://h/mcp",
            "supportedProtocolVersions": ["2026-07-28"],
        }])
    );
}

#[test]
fn a_full_configuration_passes_the_check() {
    let server = Implementation::new("weather", "1.2.3");

    assert_eq!(
        full_config().check(&server, &[ProtocolVersion::V_2026_07_28]),
        Ok(())
    );
}
