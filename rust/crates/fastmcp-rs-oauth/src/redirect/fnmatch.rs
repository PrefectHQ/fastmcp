//! Python's `fnmatch.fnmatch` on POSIX, which is `fnmatchcase`: `*` matches
//! any run of characters, `/` included, `?` any one character, and `[seq]`
//! or `[!seq]` one character in or out of `seq`.  Python `FastMCP` matches
//! redirect URI paths against allowed patterns with it.
//!
//! Python translates the pattern to a regular expression; this module reads
//! the pattern the way that translation does, including its quirks: a `[`
//! with no closing `]` is a literal `[`, `]` right after `[` or `[!` is a
//! member, a range whose end sorts before its start is dropped, and a set
//! left empty by that matches nothing.

/// One piece of a compiled pattern.
#[derive(Debug, PartialEq)]
enum Token {
    /// A character that must appear as it is.
    Literal(char),
    /// `?`: any one character.
    Any,
    /// `*`: any run of characters.
    Star,
    /// `[...]`: one character in the ranges, or out of them when negated.
    Set {
        negated: bool,
        ranges: Vec<(char, char)>,
    },
}

impl Token {
    fn matches(&self, c: char) -> bool {
        match self {
            Self::Literal(l) => *l == c,
            Self::Any | Self::Star => true,
            Self::Set { negated, ranges } => {
                ranges.iter().any(|&(lo, hi)| (lo..=hi).contains(&c)) != *negated
            }
        }
    }
}

/// The most characters a name or a pattern may have: a redirect URI's
/// limit, [`MAX_URL_LENGTH`](super::anyurl::MAX_URL_LENGTH).
const MAX_LENGTH: usize = super::anyurl::MAX_URL_LENGTH;

/// The most `*` runs a pattern may have.
const MAX_STARS: usize = 8;

#[cfg(test)]
thread_local! {
    /// How many names this thread has matched against a pattern within
    /// the limits, for tests of how often a request pays for it.
    static MATCHES: std::cell::Cell<usize> = const { std::cell::Cell::new(0) };
}

/// How many names this thread has matched against a pattern within the
/// limits.
#[cfg(test)]
pub(crate) fn matches() -> usize {
    MATCHES.with(std::cell::Cell::get)
}

/// Python's `fnmatch.fnmatchcase(name, pattern)`, except that a name or a
/// pattern longer than [`MAX_LENGTH`], or a pattern with more than
/// [`MAX_STARS`] runs of `*`, matches nothing.  Matching costs up to the
/// product of the two lengths, so the limits bound the time one request
/// can spend here.
pub(crate) fn fnmatch(name: &str, pattern: &str) -> bool {
    let too_long = |text: &str| text.chars().nth(MAX_LENGTH).is_some();
    if too_long(name) || too_long(pattern) {
        return false;
    }
    let tokens = compile(pattern);
    #[cfg(test)]
    MATCHES.with(|matches| matches.set(matches.get() + 1));
    let stars = tokens.iter().filter(|t| **t == Token::Star).count();
    let name: Vec<char> = name.chars().collect();
    stars <= MAX_STARS && glob_match(&name, &tokens)
}

/// Matches the whole of `name` against `tokens`.  When a later piece fails,
/// only the most recent `*` takes one more character: Python's translation
/// matches each `*` lazily inside an atomic group, which reaches the same
/// verdict, since every other token matches exactly one character.
fn glob_match(name: &[char], tokens: &[Token]) -> bool {
    let (mut n, mut t) = (0, 0);
    let mut backtrack: Option<(usize, usize)> = None;
    while n < name.len() || t < tokens.len() {
        match (tokens.get(t), name.get(n)) {
            (Some(Token::Star), _) => {
                backtrack = Some((t, n));
                t += 1;
            }
            (Some(token), Some(&c)) if token.matches(c) => {
                t += 1;
                n += 1;
            }
            _ => match backtrack {
                Some((star, start)) if start < name.len() => {
                    backtrack = Some((star, start + 1));
                    (t, n) = (star + 1, start + 1);
                }
                _ => return false,
            },
        }
    }
    true
}

/// Python's `fnmatch._translate`, producing tokens instead of a regular
/// expression.
fn compile(pattern: &str) -> Vec<Token> {
    let pat: Vec<char> = pattern.chars().collect();
    let mut tokens = Vec::new();
    let mut i = 0;
    while let Some(&c) = pat.get(i) {
        i += 1;
        match c {
            '*' => {
                tokens.push(Token::Star);
                while pat.get(i) == Some(&'*') {
                    i += 1;
                }
            }
            '?' => tokens.push(Token::Any),
            '[' => match set_end(&pat, i) {
                Some(end) => {
                    tokens.push(set(&pat, i, end));
                    i = end + 1;
                }
                None => tokens.push(Token::Literal('[')),
            },
            _ => tokens.push(Token::Literal(c)),
        }
    }
    tokens
}

/// The index of the `]` that closes the set starting at `start`, where a
/// `]` first in the set, or first after `!`, is a member.
fn set_end(pat: &[char], start: usize) -> Option<usize> {
    let mut j = start;
    if pat.get(j) == Some(&'!') {
        j += 1;
    }
    if pat.get(j) == Some(&']') {
        j += 1;
    }
    pat.get(j..)?.iter().position(|&c| c == ']').map(|p| p + j)
}

/// A set member, with whether it is a `-` that Python leaves unescaped and
/// so joins the members around it into a range.
type Member = (char, bool);

/// The set `pat[start..end]` as Python's translation writes it.
fn set(pat: &[char], start: usize, end: usize) -> Token {
    let stuff = pat.get(start..end).unwrap_or_default();
    let mut members: Vec<Member> = if stuff.contains(&'-') {
        range_members(stuff)
    } else {
        stuff.iter().map(|&c| (c, false)).collect()
    };
    // Python's translation turns a leading `!` into `^`, which is also how
    // `[b-a!]` comes to be negated once its empty range is dropped.
    let negated = members.first() == Some(&('!', false));
    if negated {
        members.remove(0);
    }
    Token::Set {
        negated,
        ranges: ranges(&members),
    }
}

/// The members of a set that holds a `-`.  Python splits it into chunks at
/// each `-` that can start a range, drops a range whose end sorts before its
/// start, and escapes every other `-`.
fn range_members(stuff: &[char]) -> Vec<Member> {
    let mut chunks: Vec<Vec<char>> = Vec::new();
    let mut chunk_start = 0;
    let mut search = if stuff.first() == Some(&'!') { 2 } else { 1 };
    while let Some(dash) = stuff
        .get(search..)
        .and_then(|rest| rest.iter().position(|&c| c == '-'))
    {
        let dash = dash + search;
        chunks.push(stuff.get(chunk_start..dash).unwrap_or_default().to_vec());
        chunk_start = dash + 1;
        search = dash + 3;
    }
    let last = stuff.get(chunk_start..).unwrap_or_default().to_vec();
    match chunks.last_mut() {
        Some(previous) if last.is_empty() => previous.push('-'),
        _ => chunks.push(last),
    }
    for k in (1..chunks.len()).rev() {
        let left_end = chunks.get(k - 1).and_then(|left| left.last().copied());
        let right_start = chunks.get(k).and_then(|right| right.first().copied());
        if left_end > right_start {
            let right = chunks.remove(k);
            let left = chunks.remove(k - 1);
            let kept = left.len().saturating_sub(1);
            let merged = left.into_iter().take(kept).chain(right.into_iter().skip(1));
            chunks.insert(k - 1, merged.collect());
        }
    }
    let mut members = Vec::new();
    for (index, chunk) in chunks.iter().enumerate() {
        if index > 0 {
            members.push(('-', true));
        }
        members.extend(chunk.iter().map(|&c| (c, false)));
    }
    members
}

/// The ranges a set's members stand for, read as Python's regular
/// expression parser reads a class: `a`, then `-`, then `b` is the range
/// `a..=b`, and any other member stands for itself.
fn ranges(members: &[Member]) -> Vec<(char, char)> {
    let mut ranges = Vec::new();
    let mut i = 0;
    while let Some(&(lo, _)) = members.get(i) {
        if let (Some(&(_, true)), Some(&(hi, false))) = (members.get(i + 1), members.get(i + 2)) {
            ranges.push((lo, hi));
            i += 3;
        } else {
            ranges.push((lo, lo));
            i += 1;
        }
    }
    ranges
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde::Deserialize;

    use super::fnmatch;

    #[derive(Deserialize)]
    struct Urls {
        fnmatch: Vec<Case>,
    }

    #[derive(Debug, Deserialize)]
    struct Case {
        name: String,
        pattern: String,
        #[serde(rename = "match")]
        matches: bool,
    }

    #[test]
    fn fnmatch_matches_python() {
        let urls: Urls =
            serde_json::from_str(include_str!("../../tests/golden/urls.json")).unwrap();
        let mismatches: Vec<_> = urls
            .fnmatch
            .iter()
            .filter(|c| fnmatch(&c.name, &c.pattern) != c.matches)
            .collect();
        assert!(mismatches.is_empty(), "{mismatches:#?}");
    }

    #[rstest]
    #[case::star_crosses_slash("/a/b/c", "/a*c", true)]
    #[case::stars_collapse("/abc", "/**c", true)]
    #[case::star_backtracks("/abcbd", "/*b?", true)]
    #[case::star_runs_out("/abc", "/*x", false)]
    #[case::star_empty_name("", "*", true)]
    #[case::name_longer("/ab", "/a", false)]
    #[case::pattern_longer("/a", "/ab", false)]
    #[case::case_sensitive("/A", "/a", false)]
    #[case::range("/m", "/[a-z]", true)]
    #[case::range_outside("/M", "/[a-z]", false)]
    #[case::negated_range("/M", "/[!a-z]", true)]
    #[case::two_ranges("/5", "/[a-c0-9]", true)]
    #[case::leading_dash_member("/-", "/[-a]", true)]
    #[case::trailing_dash_member("/-", "/[a-]", true)]
    #[case::empty_range_dropped("/b", "/[b-a]", false)]
    #[case::empty_range_dropped_keeps_rest("/x", "/[b-ax]", true)]
    #[case::negated_empty_range_matches_all("/q", "/[!b-a]", true)]
    #[case::dropped_range_then_bang_negates("/q", "/[b-a!x]", true)]
    #[case::dropped_range_then_bang_excludes("/x", "/[b-a!x]", false)]
    #[case::dropped_range_then_bang_alone("/q", "/[b-a!]", true)]
    #[case::chained_ranges_merge("/b", "/[c-ab-a]", false)]
    #[case::dash_inside_chunk("/-", "/[!b-a-z]", false)]
    #[case::caret_literal("/^", "/[^a]", true)]
    #[case::unicode("/\u{E9}", "/?", true)]
    fn fnmatch_edges(#[case] name: &str, #[case] pattern: &str, #[case] want: bool) {
        assert_eq!(fnmatch(name, pattern), want);
    }

    #[rstest]
    #[case::longest_name(format!("/{}", "a".repeat(2047)), "/*".to_owned(), true)]
    #[case::name_too_long(format!("/{}", "a".repeat(2048)), "/*".to_owned(), false)]
    #[case::longest_pattern("/a".to_owned(), format!("/*{}", "*a".repeat(1023)), false)]
    #[case::pattern_too_long("/a".to_owned(), format!("/{}*", "?".repeat(2047)), false)]
    #[case::most_stars("/abcdefgh".to_owned(), "/*a*b*c*d*e*f*g*h".to_owned(), true)]
    #[case::too_many_stars("/abcdefghi".to_owned(), "/*a*b*c*d*e*f*g*h*i".to_owned(), false)]
    #[case::multibyte_name_within_the_limit(format!("/{}", "\u{E9}".repeat(2047)), "/*".to_owned(), true)]
    fn fnmatch_refuses_a_name_or_pattern_past_its_limits(
        #[case] name: String,
        #[case] pattern: String,
        #[case] want: bool,
    ) {
        assert_eq!(fnmatch(&name, &pattern), want);
    }
}
