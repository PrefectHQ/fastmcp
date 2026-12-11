//! Request parameters as Starlette reads them: a query string, or a form
//! body that is URL-encoded or `multipart/form-data`.  Any other body is an
//! empty form, so a JSON token request reads as one without a `client_id`.

use axum::{
    http::{HeaderMap, StatusCode, header},
    response::Response,
};

use super::plain_text;

/// A form field's value: text, or a file upload, which no OAuth parameter
/// accepts.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) enum Value {
    Text(String),
    File,
}

/// The parameters of a request, in order, with repeats.
#[derive(Clone, Debug, Default)]
pub(crate) struct Form(Vec<(String, Value)>);

impl Form {
    /// The parameters of a query string or URL-encoded body.  Blank values
    /// are kept, as Starlette keeps them.
    pub(crate) fn urlencoded(text: &[u8]) -> Self {
        let pairs = url::form_urlencoded::parse(text);
        Self(
            pairs
                .map(|(k, v)| (k.into_owned(), Value::Text(v.into_owned())))
                .collect(),
        )
    }

    /// The form in a request body, read by its content type.
    ///
    /// # Errors
    ///
    /// Starlette's 400 for a `multipart/form-data` body it cannot read.
    pub(crate) fn body(headers: &HeaderMap, body: &[u8]) -> Result<Self, Response> {
        let content_type = headers
            .get(header::CONTENT_TYPE)
            .map_or_else(String::new, |v| {
                String::from_utf8_lossy(v.as_bytes()).into_owned()
            });
        let (kind, options) = content_type.split_once(';').unwrap_or((&content_type, ""));
        match kind.trim().to_ascii_lowercase().as_str() {
            "application/x-www-form-urlencoded" => Ok(Self::urlencoded(body)),
            "multipart/form-data" => multipart(options, body),
            _ => Ok(Self::default()),
        }
    }

    /// The last value of `key`, as Starlette's `FormData.get` and
    /// `QueryParams.get` return it.
    pub(crate) fn get(&self, key: &str) -> Option<&Value> {
        self.0.iter().rev().find(|(k, _)| k == key).map(|(_, v)| v)
    }

    /// The last value of `key` when it is text: the MCP SDK's
    /// `best_effort_extract_string`.
    pub(crate) fn text(&self, key: &str) -> Option<&str> {
        match self.get(key) {
            Some(Value::Text(text)) => Some(text),
            _ => None,
        }
    }

    /// Adds a text field, which `get` then returns.
    pub(crate) fn push(&mut self, key: &str, value: String) {
        self.0.push((key.to_owned(), Value::Text(value)));
    }

    pub(crate) fn contains(&self, key: &str) -> bool {
        self.get(key).is_some()
    }
}

fn invalid(text: &str) -> Response {
    plain_text(StatusCode::BAD_REQUEST, text)
}

/// Reads a `multipart/form-data` body.  It accepts what a browser or an
/// HTTP library sends, and refuses with Starlette's words anything it
/// cannot split into parts.
fn multipart(options: &str, body: &[u8]) -> Result<Form, Response> {
    let boundary = options.split(';').find_map(|option| {
        let (name, value) = option.split_once('=')?;
        (name.trim().eq_ignore_ascii_case("boundary"))
            .then(|| value.trim().trim_matches('"').to_owned())
    });
    let Some(boundary) = boundary.filter(|b| !b.is_empty()) else {
        return Err(invalid("Missing boundary in multipart."));
    };
    parts(&boundary, body).ok_or_else(|| invalid("Invalid multipart data."))
}

fn parts(boundary: &str, body: &[u8]) -> Option<Form> {
    let delimiter = format!("--{boundary}");
    let mut rest = body.strip_prefix(delimiter.as_bytes())?;
    let separator = format!("\r\n--{boundary}");
    let mut fields = Vec::new();
    loop {
        if rest.starts_with(b"--") {
            return Some(Form(fields));
        }
        rest = rest.strip_prefix(b"\r\n")?;
        let end = find(rest, separator.as_bytes())?;
        let (part, after) = rest.split_at(end);
        fields.push(field(part)?);
        rest = after.get(separator.len()..)?;
    }
}

/// A part's name and value, from its `Content-Disposition` header.
fn field(part: &[u8]) -> Option<(String, Value)> {
    let split = find(part, b"\r\n\r\n")?;
    let (head, content) = part.split_at(split);
    let content = content.get(4..)?;
    let head = String::from_utf8_lossy(head);
    let disposition = head.split("\r\n").find_map(|line| {
        let (name, value) = line.split_once(':')?;
        name.trim()
            .eq_ignore_ascii_case("content-disposition")
            .then_some(value)
    })?;
    let parameter = |wanted: &str| {
        disposition.split(';').find_map(|option| {
            let (name, value) = option.split_once('=')?;
            (name.trim() == wanted).then(|| value.trim().trim_matches('"').to_owned())
        })
    };
    let name = parameter("name")?;
    if parameter("filename").is_some() {
        return Some((name, Value::File));
    }
    Some((
        name,
        Value::Text(String::from_utf8_lossy(content).into_owned()),
    ))
}

fn find(haystack: &[u8], needle: &[u8]) -> Option<usize> {
    haystack
        .windows(needle.len())
        .position(|window| window == needle)
}
