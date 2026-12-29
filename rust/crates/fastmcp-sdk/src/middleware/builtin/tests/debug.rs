use rstest::rstest;

use super::support::echo;
use crate::{
    Context,
    middleware::{
        DetailedTimingMiddleware, ErrorHandlingMiddleware, InjectedTool, LoggingMiddleware,
        ResponseLimitingMiddleware, RetryMiddleware, StructuredLoggingMiddleware, TimingMiddleware,
        Usage, UsageMiddleware, UserId,
    },
};

/// The `Debug` text of a middleware, which must name the type and keep
/// secrets out.
#[rstest]
#[case::logging(format!("{:?}", LoggingMiddleware::default()), "LoggingMiddleware")]
#[case::structured(
    format!("{:?}", StructuredLoggingMiddleware::default()),
    "StructuredLoggingMiddleware"
)]
#[case::retry(format!("{:?}", RetryMiddleware::default()), "RetryMiddleware")]
#[case::error_handling(
    format!("{:?}", ErrorHandlingMiddleware::default()),
    "ErrorHandlingMiddleware"
)]
#[case::injected_tool(format!("{:?}", InjectedTool::from(echo())), "InjectedTool")]
#[case::usage(
    format!(
        "{:?}",
        UsageMiddleware::new(|_: &Context, _: &Usage| {}, UserId::Omit)
    ),
    "UsageMiddleware"
)]
fn debug_output_names_the_type(#[case] text: String, #[case] name: &str) {
    assert!(text.starts_with(name), "{text}");
}

#[rstest]
#[case::hashed(UserId::hashed("pepper"), "Hashed(<redacted>)")]
#[case::raw(UserId::Raw, "Raw")]
#[case::omit(UserId::Omit, "Omit")]
fn a_user_id_never_prints_its_salt(#[case] user: UserId, #[case] expected: &str) {
    assert_eq!(format!("{user:?}"), expected);
}

#[test]
fn the_defaults_match_new() {
    let limit = ResponseLimitingMiddleware::default();

    assert_eq!(
        (
            format!("{limit:?}"),
            format!("{:?}", TimingMiddleware::default()),
            format!("{:?}", DetailedTimingMiddleware::default()),
        ),
        (
            format!("{:?}", ResponseLimitingMiddleware::new()),
            format!("{:?}", TimingMiddleware::new()),
            format!("{:?}", DetailedTimingMiddleware::new()),
        )
    );
}
