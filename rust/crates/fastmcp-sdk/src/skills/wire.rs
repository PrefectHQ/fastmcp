//! The bytes the other ports produce for a skill: file URIs, MIME types,
//! the `_manifest` listing, and the `SKILL.md` that `Skill::new` writes.

use std::{collections::BTreeMap, fmt::Write};

use crate::protocol::JsonObject;

/// The `skill://` URI of `file` in the skill `name`.  Both parts are
/// percent-encoded as Python's `urllib.parse.quote(x, safe="/")` does.
pub(crate) fn file_uri(name: &str, file: &str) -> String {
    format!("skill://{}/{}", quote(name), quote(file))
}

/// Keeps `A-Z`, `a-z`, `0-9`, `_.-~`, and `/`, and percent-encodes every
/// other byte.
pub(crate) fn quote(text: &str) -> String {
    text.bytes().fold(String::new(), |mut out, byte| {
        if byte.is_ascii_alphanumeric() || b"_.-~/".contains(&byte) {
            out.push(char::from(byte));
        } else {
            let _ = write!(out, "%{byte:02X}");
        }
        out
    })
}

/// Decodes `%XX` escapes as Python's `urllib.parse.unquote` does: an escape
/// that is not two hex digits stays as written.  Decoded bytes that are not
/// UTF-8 give `None`, where Python makes them U+FFFD, because two such URIs
/// would otherwise name the same path.
pub(crate) fn unquote(text: &str) -> Option<String> {
    let bytes = text.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut index = 0;
    while let Some(&byte) = bytes.get(index) {
        let escape = bytes.get(index + 1..index + 3).filter(|_| byte == b'%');
        if let Some(decoded) =
            escape.and_then(|hex| u8::from_str_radix(std::str::from_utf8(hex).ok()?, 16).ok())
        {
            out.push(decoded);
            index += 3;
        } else {
            out.push(byte);
            index += 1;
        }
    }
    String::from_utf8(out).ok()
}

/// The MIME type the Python port gives a skill file, from its extension, or
/// `application/octet-stream`.  This is the part of Python's built-in
/// `mimetypes` table that skills use; Python also registers `.md` as
/// `text/markdown`.
pub(crate) fn mime_type(path: &str) -> &'static str {
    let file = path.rsplit('/').next().unwrap_or(path);
    let extension = file
        .rsplit_once('.')
        .map(|(_, extension)| extension.to_ascii_lowercase());
    match extension.as_deref() {
        Some("md" | "markdown") => "text/markdown",
        Some("txt" | "text") => "text/plain",
        Some("html" | "htm") => "text/html",
        Some("css") => "text/css",
        Some("csv") => "text/csv",
        Some("js" | "mjs") => "text/javascript",
        Some("py") => "text/x-python",
        Some("xml") => "text/xml",
        Some("json") => "application/json",
        Some("sh") => "application/x-sh",
        Some("pdf") => "application/pdf",
        Some("zip") => "application/zip",
        Some("png") => "image/png",
        Some("jpg" | "jpeg") => "image/jpeg",
        Some("gif") => "image/gif",
        Some("svg") => "image/svg+xml",
        _ => "application/octet-stream",
    }
}

/// The JSON of a skill's `_manifest` resource, byte for byte as Python's
/// `json.dumps({"skill": .., "files": [..]}, indent=2)` writes it.
pub(crate) fn manifest(name: &str, files: &BTreeMap<String, Vec<u8>>) -> String {
    let entries: Vec<String> = files
        .iter()
        .map(|(path, content)| {
            format!(
                "\n    {{\n      \"path\": {},\n      \"size\": {},\n      \"hash\": \"{}\"\n    }}",
                python_json(path),
                content.len(),
                crate::protocol::sha256_digest(content)
            )
        })
        .collect();
    format!(
        "{{\n  \"skill\": {},\n  \"files\": [{}\n  ]\n}}",
        python_json(name),
        entries.join(",")
    )
}

/// `text` as Python's `json.dumps` writes a string by default: every
/// character outside printable ASCII is a `\u` escape.
pub(crate) fn python_json(text: &str) -> String {
    let mut out = String::from("\"");
    for c in text.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            '\u{8}' => out.push_str("\\b"),
            '\u{c}' => out.push_str("\\f"),
            ' '..='~' => out.push(c),
            _ => {
                for unit in c.encode_utf16(&mut [0; 2]) {
                    let _ = write!(out, "\\u{unit:04x}");
                }
            }
        }
    }
    out.push('"');
    out
}

/// The `SKILL.md` that `Skill::new` writes.  Each value is a plain YAML
/// scalar when that reads back as the same string under YAML 1.1, and a
/// double-quoted scalar, which a JSON string is, otherwise.
pub(crate) fn render_skill_md(frontmatter: &JsonObject, instructions: &str) -> Vec<u8> {
    let header: String = ["name", "description"]
        .iter()
        .filter_map(|key| {
            Some(format!(
                "{key}: {}\n",
                yaml_scalar(frontmatter.get(*key)?.as_str()?)
            ))
        })
        .collect();
    format!("---\n{header}---\n{instructions}").into_bytes()
}

/// Words YAML 1.1 reads as a boolean or null.
const YAML_WORDS: &[&str] = &["yes", "no", "true", "false", "on", "off", "null", "y", "n"];

fn yaml_scalar(text: &str) -> String {
    let plain_characters = text
        .bytes()
        .all(|b| b.is_ascii_alphanumeric() || b" _.,;()/+-".contains(&b));
    let first = text.bytes().next().is_some_and(|b| b.is_ascii_alphabetic());
    let last = text.bytes().last().is_some_and(|b| b != b' ');
    let word = YAML_WORDS.contains(&text.to_ascii_lowercase().as_str());
    if plain_characters && first && last && !word {
        text.to_owned()
    } else {
        python_json(text)
    }
}

#[cfg(test)]
mod tests {
    use std::collections::BTreeMap;

    use rstest::rstest;
    use serde_json::json;

    use super::{file_uri, manifest, mime_type, python_json, render_skill_md, unquote};

    #[rstest]
    #[case::plain("my-skill", "SKILL.md", "skill://my-skill/SKILL.md")]
    #[case::space_and_plus("my skill", "a+b.md", "skill://my%20skill/a%2Bb.md")]
    #[case::nested("s", "ref/a_b~c.md", "skill://s/ref/a_b~c.md")]
    #[case::unicode("s", "é.md", "skill://s/%C3%A9.md")]
    fn file_uris_are_quoted_as_python_quotes_them(
        #[case] name: &str,
        #[case] file: &str,
        #[case] uri: &str,
    ) {
        assert_eq!(file_uri(name, file), uri);
    }

    #[rstest]
    #[case::escapes("a%20b%2Bc", Some("a b+c"))]
    #[case::lowercase_hex("%c3%a9", Some("é"))]
    #[case::not_hex("100%zz", Some("100%zz"))]
    #[case::short("a%2", Some("a%2"))]
    #[case::not_utf8("%ff", None)]
    fn unquote_decodes_as_python_does(#[case] text: &str, #[case] decoded: Option<&str>) {
        assert_eq!(unquote(text).as_deref(), decoded);
    }

    #[rstest]
    #[case::markdown("SKILL.md", "text/markdown")]
    #[case::upper_case("README.MD", "text/markdown")]
    #[case::markdown_long("a.markdown", "text/markdown")]
    #[case::text("a.txt", "text/plain")]
    #[case::text_long("a.text", "text/plain")]
    #[case::html("a.html", "text/html")]
    #[case::htm("a.htm", "text/html")]
    #[case::css("a.css", "text/css")]
    #[case::csv("a.csv", "text/csv")]
    #[case::js("a.js", "text/javascript")]
    #[case::mjs("a.mjs", "text/javascript")]
    #[case::python("scripts/run.py", "text/x-python")]
    #[case::xml("a.xml", "text/xml")]
    #[case::json("a.json", "application/json")]
    #[case::shell("a.sh", "application/x-sh")]
    #[case::pdf("a.pdf", "application/pdf")]
    #[case::zip("a.zip", "application/zip")]
    #[case::png("a.png", "image/png")]
    #[case::jpg("a.jpg", "image/jpeg")]
    #[case::jpeg("a.jpeg", "image/jpeg")]
    #[case::gif("a.gif", "image/gif")]
    #[case::svg("a.svg", "image/svg+xml")]
    #[case::unknown("a.bin", "application/octet-stream")]
    #[case::no_extension("Makefile", "application/octet-stream")]
    #[case::dot_in_directory("v1.2/notes", "application/octet-stream")]
    fn mime_types_follow_the_extension(#[case] path: &str, #[case] mime: &str) {
        assert_eq!(mime_type(path), mime);
    }

    #[test]
    fn the_manifest_is_python_json() {
        let files = BTreeMap::from([
            ("SKILL.md".to_owned(), b"x".to_vec()),
            ("é.md".to_owned(), Vec::new()),
        ]);

        assert_eq!(
            manifest("s", &files),
            "{\n  \"skill\": \"s\",\n  \"files\": [\n    {\n      \"path\": \"SKILL.md\",\n      \"size\": 1,\n      \"hash\": \"sha256:2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881\"\n    },\n    {\n      \"path\": \"\\u00e9.md\",\n      \"size\": 0,\n      \"hash\": \"sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\"\n    }\n  ]\n}"
        );
    }

    #[test]
    fn python_json_escapes_like_json_dumps() {
        assert_eq!(
            python_json("\"\\\n\r\t\u{8}\u{c}é😀~"),
            r#""\"\\\n\r\t\b\f\u00e9\ud83d\ude00~""#
        );
    }

    #[rstest]
    #[case::plain(
        "Sort bugs, quickly (v2) / a+b - c.",
        "Sort bugs, quickly (v2) / a+b - c."
    )]
    #[case::colon("a: b", "\"a: b\"")]
    #[case::boolean_word("Yes", "\"Yes\"")]
    #[case::null_word("null", "\"null\"")]
    #[case::leading_digit("2024-01-01", "\"2024-01-01\"")]
    #[case::trailing_space("a ", "\"a \"")]
    #[case::empty("", "\"\"")]
    fn values_are_quoted_only_when_yaml_would_misread_them(
        #[case] text: &str,
        #[case] scalar: &str,
    ) {
        let frontmatter = json!({ "description": text }).as_object().cloned().unwrap();

        assert_eq!(
            String::from_utf8(render_skill_md(&frontmatter, "Body")).unwrap(),
            format!("---\ndescription: {scalar}\n---\nBody")
        );
    }
}
