//! Component versions shared with the Python and Go ports.

use std::cmp::Ordering::{self, Equal, Less};

use fastmcp::versions::{VersionSpec, compare_versions, version_sort_key};
use rstest::rstest;

#[rstest]
#[case("1.9", "1.10", Less)]
#[case("2", "10", Less)]
#[case("2.0", "1!0.1", Less)]
#[case("99999999999999999999", "100000000000000000000", Less)]
#[case("1.0.dev456", "1.0a1", Less)]
#[case("1.0.dev1", "1.0.dev2", Less)]
#[case("1.0a.dev0", "1.0a.dev1", Less)]
#[case("1.0.post2.dev2", "1.0.post2.dev10", Less)]
#[case("1.0a1", "1.0a2.dev456", Less)]
#[case("1.0a12.dev456", "1.0a12", Less)]
#[case("1.0a12", "1.0b1.dev456", Less)]
#[case("1.0b2", "1.0b2.post345.dev456", Less)]
#[case("1.0b2.post345.dev456", "1.0b2.post345", Less)]
#[case("1.0b2.post345", "1.0rc1.dev456", Less)]
#[case("1.0rc1.dev456", "1.0rc1", Less)]
#[case("1.0rc1", "1.0", Less)]
#[case("1.0", "1.0+abc.5", Less)]
#[case("1.0+abc.5", "1.0+abc.7", Less)]
#[case("1.0+abc.7", "1.0+5", Less)]
#[case("1.0+5", "1.0.post456.dev34", Less)]
#[case("1.0.post456.dev34", "1.0.post456", Less)]
#[case("1.0.post456", "1.0.15", Less)]
#[case("1.0.15", "1.1.dev1", Less)]
#[case("1.0+abc", "1.0+abc.1", Less)]
#[case("1.0+2", "1.0+10", Less)]
#[case("1.0+abc", "1.0+abe", Less)]
#[case("1.0", "1.0.0", Equal)]
#[case("0", "0.0", Equal)]
#[case("0!1.0", "1.0", Equal)]
#[case("01.002", "1.2", Equal)]
#[case("1.0alpha1", "1.0a1", Equal)]
#[case("1.0-a.1", "1.0a1", Equal)]
#[case("1.0beta2", "1.0b2", Equal)]
#[case("1.0c1", "1.0rc1", Equal)]
#[case("1.0pre1", "1.0rc1", Equal)]
#[case("1.0preview1", "1.0rc1", Equal)]
#[case("1.0a", "1.0a0", Equal)]
#[case("1.0-1", "1.0.post1", Equal)]
#[case("1.0rev1", "1.0.post1", Equal)]
#[case("1.0r1", "1.0.post1", Equal)]
#[case("1.0_post_1", "1.0.post1", Equal)]
#[case("1.0post", "1.0.post0", Equal)]
#[case("1.0dev", "1.0.dev0", Equal)]
#[case("1.0-dev-3", "1.0.dev3", Equal)]
#[case("1.0+ABC", "1.0+abc", Equal)]
#[case("1.0+abc-1_2", "1.0+abc.1.2", Equal)]
#[case("1.0+01", "1.0+1", Equal)]
#[case("1.0RC1", "1.0rc1", Equal)]
#[case("V1.0", "1.0", Equal)]
#[case(" 1.0\n", "1.0", Equal)]
#[case("\x1c1.0\u{3000}", "1.0", Equal)]
#[case("vvv2", "2", Equal)]
#[case("v 2", "2", Equal)]
#[case("2024-01-01", "2025-01-01", Less)]
#[case("alpha", "beta", Less)]
#[case("foo", "vfoo", Less)]
#[case("999.0", "aaa", Less)]
#[case("999.0", "1..0", Less)]
#[case("999.0", "1.0+", Less)]
#[case("999.0", "1.0+a..b", Less)]
#[case("999.0", "1.0-", Less)]
#[case("999.0", "1!", Less)]
#[case("999.0", "1.0+\u{212a}", Less)]
#[case("999.0", "١", Less)]
#[case("999.0", " vv1.0", Less)]
fn compares_like_python(#[case] a: &str, #[case] b: &str, #[case] order: Ordering) {
    assert_eq!(compare_versions(Some(a), Some(b)), order);
    assert_eq!(compare_versions(Some(b), Some(a)), order.reverse());
}

#[test]
fn unversioned_sorts_first() {
    assert_eq!(compare_versions(None, None), Equal);
    assert_eq!(compare_versions(None, Some("0")), Less);
    assert_eq!(compare_versions(None, Some("alpha")), Less);
}

#[test]
fn only_selection_breaks_ties_by_spelling() {
    let mut versions = ["1", "latest", "2.0", "1.0", "v1.5", "10"];
    versions.sort_by_key(|&v| version_sort_key(Some(v)));
    assert_eq!(versions, ["1", "1.0", "v1.5", "2.0", "10", "latest"]);
    assert_eq!(compare_versions(Some("1"), Some("1.0")), Equal);
}

#[test]
fn version_constraints_round_trip_as_json() -> serde_json::Result<()> {
    let fields = serde_json::json!({"gte": "1", "lt": "3"});
    let spec = serde_json::from_value::<VersionSpec>(fields.clone())?;
    assert!(spec.matches(Some("v2")));
    assert_eq!(serde_json::to_value(spec)?, fields);
    Ok(())
}

#[rstest]
#[case(VersionSpec::default(), "anything", true)]
#[case(VersionSpec::exact("1.0"), "v1", true)]
#[case(VersionSpec::exact("latest"), "LATEST", false)]
#[case(VersionSpec::exact("5.0").lt("2.0"), "5", true)]
#[case(VersionSpec::default().gte("v1").lt("3"), "0", false)]
#[case(VersionSpec::default().gte("v1").lt("3"), "1.0", true)]
#[case(VersionSpec::default().gte("v1").lt("3"), "2", true)]
#[case(VersionSpec::default().gte("v1").lt("3"), "3", false)]
#[case(VersionSpec::default().gte("2.0"), "latest", true)]
fn matches_exact_and_half_open_ranges(
    #[case] spec: VersionSpec,
    #[case] version: &str,
    #[case] expected: bool,
) {
    assert_eq!(spec.matches(Some(version)), expected);
    assert_eq!(spec.matches_versioned(Some(version)), expected);
    assert!(spec.matches(None));
    assert!(!spec.matches_versioned(None));
}

fn range(lower: &str, upper: &str) -> VersionSpec {
    VersionSpec::default().gte(lower).lt(upper)
}

#[rstest]
#[case(range("1", "5"), range("2", "4"), range("2", "4"))]
#[case(VersionSpec::default().gte("2"), VersionSpec::default().lt("4"), range("2", "4"))]
#[case(VersionSpec::exact("1.0"), VersionSpec::default().lt("3"), VersionSpec::exact("1.0"))]
#[case(VersionSpec::default(), VersionSpec::default(), VersionSpec::default())]
fn intersections_take_tighter_bounds(
    #[case] a: VersionSpec,
    #[case] b: VersionSpec,
    #[case] expected: VersionSpec,
) {
    assert_eq!(a.intersect(&b), expected);
    assert_eq!(b.intersect(&a), expected);
}

#[rstest]
#[case(VersionSpec::exact("1"), VersionSpec::exact("1.0"))]
#[case(range("1", "4"), range("1.0", "4.0"))]
fn intersections_preserve_equivalent_left_spelling(
    #[case] left: VersionSpec,
    #[case] right: VersionSpec,
) {
    assert_eq!(left.intersect(&right), left);
}

#[rstest]
#[case(VersionSpec::exact("2"), VersionSpec::default().lt("2"))]
#[case(VersionSpec::exact("1"), VersionSpec::exact("2"))]
#[case(VersionSpec::default().gte("2"), VersionSpec::default().lt("1"))]
fn disjoint_specs_match_only_unversioned(#[case] a: VersionSpec, #[case] b: VersionSpec) {
    let both = a.intersect(&b);
    assert!(both.matches(None));
    assert!(!both.matches(Some("1")));
    assert!(!both.matches(Some("2")));
    assert!(!both.matches(Some("__impossible__")));
    assert!(!b.intersect(&a).matches(Some("2")));
}
