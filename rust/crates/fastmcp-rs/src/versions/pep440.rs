//! PEP 440 comparison keys. Field order follows Python packaging's
//! comparison tuple, including the special position of dev-only releases.

use std::sync::LazyLock;

use regex::Regex;

#[derive(PartialEq, Eq, PartialOrd, Ord)]
pub(super) struct Version<'a> {
    epoch: Number<'a>,
    release: Vec<Number<'a>>,
    pre: Phase,
    pre_number: Number<'a>,
    post: Option<Number<'a>>,
    dev: Development<'a>,
    local: Vec<Local<'a>>,
}

#[derive(PartialEq, Eq, PartialOrd, Ord)]
enum Phase {
    Development,
    Alpha,
    Beta,
    Candidate,
    Final,
}

#[derive(PartialEq, Eq, PartialOrd, Ord)]
enum Development<'a> {
    Build(Number<'a>),
    Released,
}

#[derive(PartialEq, Eq, PartialOrd, Ord)]
enum Local<'a> {
    Text(String),
    Numeric(Number<'a>),
}

// PEP 440 puts no machine-word limit on release numbers. For strings
// without leading zeroes, length then text gives the same order as integers.
type Number<'a> = (usize, &'a str);

fn number(text: &str) -> Number<'_> {
    let digits = text.trim_start_matches('0');
    (digits.len(), digits)
}

fn local(part: &str) -> Local<'_> {
    if part.bytes().all(|b| b.is_ascii_digit()) {
        Local::Numeric(number(part))
    } else {
        Local::Text(part.to_ascii_lowercase())
    }
}

// Case folding inside the pattern is ASCII only. For example a Unicode
// Kelvin sign in a local label must not compare equal to a lowercase k.
#[expect(clippy::expect_used, reason = "the version pattern is a constant")]
static VERSION: LazyLock<Regex> = LazyLock::new(|| {
    Regex::new(
        r"(?ix-u)
        ^ v? (?: (?<epoch>[0-9]+) ! )?
        (?<release>[0-9]+ (?: \.[0-9]+ )*)
        (?: [._-]? (?<pre>alpha|a|beta|b|preview|pre|c|rc) [._-]? (?<pre_n>[0-9]*) )?
        (?: - (?<post_n>[0-9]+) | [._-]? (?:post|rev|r) [._-]? (?<post>[0-9]*) )?
        (?: [._-]? dev [._-]? (?<dev>[0-9]*) )?
        (?: \+ (?<local>[a-z0-9]+ (?: [._-][a-z0-9]+ )*) )? $
    ",
    )
    .expect("valid version pattern")
});

pub(super) fn parse(version: &str) -> Option<Version<'_>> {
    // Python counts four additional separators as whitespace.
    let version =
        version.trim_matches(|c: char| c.is_whitespace() || ('\x1c'..='\x1f').contains(&c));
    let parts = VERSION.captures(version)?;
    let field = |name| parts.name(name).map(|m| m.as_str());
    let mut release: Vec<_> = field("release")?.split('.').map(number).collect();
    while release.last() == Some(&(0, "")) {
        release.pop();
    }
    let post = field("post_n").or(field("post")).map(number);
    let dev = field("dev").map(number);
    let pre = match field("pre").map(str::to_ascii_lowercase).as_deref() {
        Some("a" | "alpha") => Phase::Alpha,
        Some("b" | "beta") => Phase::Beta,
        Some(_) => Phase::Candidate,
        None if post.is_none() && dev.is_some() => Phase::Development,
        None => Phase::Final,
    };
    let local =
        field("local").map_or_else(Vec::new, |s| s.split(['.', '-', '_']).map(local).collect());
    Some(Version {
        epoch: number(field("epoch").unwrap_or_default()),
        release,
        pre,
        pre_number: number(field("pre_n").unwrap_or_default()),
        post,
        dev: dev.map_or(Development::Released, Development::Build),
        local,
    })
}
