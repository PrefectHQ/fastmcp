//! Encode parameter values before adding style delimiters so that data
//! cannot introduce another path segment, query pair or cookie.
use super::{OpenApiProvider, Operation};
use oas3::spec::{Parameter, ParameterIn, ParameterStyle as Style};
use percent_encoding::{
    AsciiSet, CONTROLS, NON_ALPHANUMERIC, percent_decode_str, utf8_percent_encode,
};
use reqwest::{
    Request, Url,
    header::{COOKIE, HeaderMap, HeaderName, HeaderValue},
};
use serde_json::{Map, Value};

pub(super) fn scalar(value: &Value) -> String {
    match value {
        Value::String(text) => text.clone(),
        Value::Number(n) if n.is_f64() => {
            let f = n.as_f64().unwrap_or_default();
            if f.abs() >= 1e16 || (f != 0.0 && f.abs() < 1e-4) {
                let text = format!("{f:e}");
                let (digits, power) = text.split_once('e').unwrap_or_default();
                return format!("{digits}e{:+03}", power.parse::<i32>().unwrap_or_default());
            }
            n.to_string()
        }
        _ => value.to_string(),
    }
}

fn simple(
    value: &Value,
    explode: bool,
    encode: impl Fn(String) -> Result<String, String>,
) -> Result<String, String> {
    let mut parts = vec![];
    match value {
        Value::Object(fields) => {
            for (k, v) in fields {
                let key = encode(k.clone())?;
                let item = encode(scalar(v))?;
                let sep = if explode { "=" } else { "," };
                parts.push(format!("{key}{sep}{item}"));
            }
        }
        Value::Array(list) => {
            for v in list {
                if let Value::Array(inner) = v {
                    for item in inner {
                        parts.push(encode(scalar(item))?);
                    }
                } else {
                    parts.push(encode(scalar(v))?);
                }
            }
        }
        _ => parts.push(encode(scalar(value))?),
    }
    Ok(parts.join(","))
}

const PATH: &AsciiSet = &NON_ALPHANUMERIC.remove(b'-').remove(b'_').remove(b'~');

fn check_path(text: &str) -> Result<(), &'static str> {
    let mut decoded = text.to_owned();
    for _ in 0..32 {
        if decoded.split(['/', '\\']).any(|s| matches!(s, "." | "..")) {
            return Err("cannot contain dot segments");
        }
        let next = percent_decode_str(&decoded).decode_utf8_lossy();
        if next == decoded {
            return Ok(());
        }
        decoded = next.into_owned();
    }
    Err("has too many encoding layers")
}

fn segment(p: &Parameter, value: &Value) -> Result<String, String> {
    let name = &p.name;
    let explode = p.explode.unwrap_or(false);
    let s = simple(value, explode, |item| {
        check_path(&item).map_err(|e| format!("ValueError: Path parameter '{name}' {e}"))?;
        Ok(utf8_percent_encode(&item, PATH).to_string())
    })?;
    match p.style {
        Some(Style::Label) => {
            if s.trim_matches(',').is_empty() {
                return Err(format!(
                    "ValueError: Path parameter '{name}' cannot serialize to a dot segment"
                ));
            }
            Ok(format!(
                ".{}",
                if explode { s.replace(',', ".") } else { s }
            ))
        }
        Some(Style::Matrix) if explode && value.is_object() => {
            Ok(format!(";{}", s.replace(',', ";")))
        }
        Some(Style::Matrix) => {
            let prefix = format!(";{}=", utf8_percent_encode(name, PATH));
            Ok(format!(
                "{prefix}{}",
                if explode && value.is_array() {
                    s.replace(',', &prefix)
                } else {
                    s
                }
            ))
        }
        _ => Ok(s),
    }
}

fn query(p: &Parameter, value: &Value, out: &mut Vec<(String, String)>) {
    let delimiter = match p.style {
        Some(Style::PipeDelimited) => "|",
        Some(Style::SpaceDelimited) => " ",
        _ => ",",
    };
    let explode = p.explode.unwrap_or(!value.is_array() || delimiter == ",");
    let mut parts = vec![];
    match value {
        Value::Array(values) => {
            for v in values {
                if explode {
                    out.push((p.name.clone(), scalar(v)));
                } else {
                    parts.push(scalar(v));
                }
            }
        }
        Value::Object(fields) => {
            for (k, v) in fields {
                if explode {
                    let name = if p.style == Some(Style::DeepObject) {
                        format!("{}[{k}]", p.name)
                    } else {
                        k.clone()
                    };
                    out.push((name, scalar(v)));
                } else {
                    parts.extend([k.clone(), scalar(v)]);
                }
            }
        }
        _ => parts.push(scalar(value)),
    }
    if !parts.is_empty() {
        out.push((p.name.clone(), parts.join(delimiter)));
    }
}

const COOKIE_VALUE: &AsciiSet = &CONTROLS
    .add(b' ')
    .add(b'"')
    .add(b',')
    .add(b';')
    .add(b'\\')
    .add(b'%');
const COOKIE_NAME: &AsciiSet = &COOKIE_VALUE.add(b'=');

fn cookies(p: &Parameter, value: &Value, out: &mut Vec<String>) -> Result<(), String> {
    let name = &p.name;
    let explode = p.explode.unwrap_or(true);
    let mut parts = vec![];
    let mut add = |key: Option<&str>, item: &Value| -> Result<(), String> {
        if item.is_array() || item.is_object() {
            let kind = if item.is_array() { "list" } else { "dict" };
            return Err(format!(
                "ValueError: Cookie parameter '{name}' contains a nested {kind}; cookie form serialization supports only scalar values"
            ));
        }
        if explode {
            let k = utf8_percent_encode(key.unwrap_or(name), COOKIE_NAME);
            out.push(format!(
                "{k}={}",
                utf8_percent_encode(&scalar(item), COOKIE_VALUE)
            ));
        } else {
            if let Some(k) = key {
                parts.push(utf8_percent_encode(k, COOKIE_NAME).to_string());
            }
            parts.push(utf8_percent_encode(&scalar(item), COOKIE_NAME).to_string());
        }
        Ok(())
    };
    match value {
        Value::Array(items) => {
            for v in items {
                add(None, v)?;
            }
        }
        Value::Object(fields) => {
            for (k, v) in fields {
                add(Some(k), v)?;
            }
        }
        _ => add(None, value)?,
    }
    if !parts.is_empty() {
        out.push(format!(
            "{}={}",
            utf8_percent_encode(name, COOKIE_NAME),
            parts.join(",")
        ));
    }
    Ok(())
}

fn header(p: &Parameter, value: &Value, headers: &mut HeaderMap) -> Result<(), String> {
    let key = HeaderName::try_from(&p.name).map_err(|_| "invalid header name")?;
    if matches!(
        key.as_str(),
        "host"
            | "content-length"
            | "transfer-encoding"
            | "connection"
            | "upgrade"
            | "proxy-authorization"
    ) {
        return Err(format!("Header parameter '{}' is reserved", p.name));
    }
    let text = simple(value, p.explode.unwrap_or(false), Ok)?;
    let value = HeaderValue::try_from(text).map_err(|_| {
        format!(
            "Header parameter '{}' contains a line break or invalid character",
            p.name
        )
    })?;
    headers.insert(key, value);
    Ok(())
}

impl OpenApiProvider {
    pub(super) fn request(
        &self,
        op: &Operation,
        mut args: Map<String, Value>,
        incoming: Option<&HeaderMap>,
    ) -> Result<Request, String> {
        let mut path = op.path.clone();
        let mut headers = HeaderMap::new();
        let mut pairs = vec![];
        let mut jar = vec![];
        for (arg, p) in &op.parameters {
            let Some(value) = args.remove(arg).filter(|v| !v.is_null()) else {
                if p.location == ParameterIn::Path {
                    return Err(format!("Missing required arguments: {arg}"));
                }
                continue;
            };
            match p.location {
                ParameterIn::Path => {
                    path = path.replace(&format!("{{{}}}", p.name), &segment(p, &value)?);
                }
                ParameterIn::Query => query(p, &value, &mut pairs),
                ParameterIn::Cookie => cookies(p, &value, &mut jar)?,
                ParameterIn::Header => header(p, &value, &mut headers)?,
            }
        }
        if !jar.is_empty() {
            if let Some(value) = headers.get(COOKIE).and_then(|h| h.to_str().ok()) {
                jar.insert(0, value.into());
            }
            headers.insert(
                COOKIE,
                HeaderValue::try_from(jar.join("; ")).map_err(|_| "invalid cookie")?,
            );
        }
        let mut url = route_url(&self.base, &path)?;
        if !pairs.is_empty() {
            url.query_pairs_mut().extend_pairs(pairs);
        }
        let mut request = Request::new(op.method.clone(), url);
        *request.headers_mut() = headers;
        if let Some(body) = &op.body {
            body.write(&mut request, args)?;
        }
        if let Some(incoming) = incoming {
            self.forward(incoming, request.headers_mut());
        }
        Ok(request)
    }

    pub(super) fn forward(&self, incoming: &HeaderMap, out: &mut HeaderMap) {
        for key in incoming.keys() {
            if !out.contains_key(key)
                && key != "accept-encoding"
                && !key.as_str().starts_with("mcp-")
                && self
                    .forwarded
                    .as_ref()
                    .is_none_or(|names| names.iter().any(|n| n == key.as_str()))
            {
                for v in incoming.get_all(key) {
                    out.append(key, v.clone());
                }
            }
        }
    }
}

fn route_url(base: &Url, path: &str) -> Result<Url, String> {
    if !path.starts_with('/')
        || path.contains(['{', '}', '?', '#', '\\'])
        || path.chars().any(char::is_control)
    {
        return Err("invalid operation path".into());
    }
    check_path(path)?;
    // Setting just the path preserves both the configured origin and its
    // path prefix even for a path template beginning with two slashes.
    let mut url = base.clone();
    url.set_path(&format!(
        "{}/{}",
        base.path().trim_end_matches('/'),
        path.trim_start_matches('/')
    ));
    Ok(url)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::{Kind, OpenApi, RouteMap};
    use rstest::rstest;
    use serde_json::json;

    fn spec() -> Value {
        json!({"openapi":"3.1.0","info":{"title":"a","version":"1"},"paths":{"//other.test/{id}":{"get":{"operationId":"fetch","parameters":[
            {"name":"id","in":"path","required":true,"schema":{"type":"string"}},
            {"name":"Host","in":"header"},{"name":"Cookie","in":"header"},{"name":"X-Span","in":"header"},{"name":"theme","in":"cookie"}
        ]}}}})
    }

    #[test]
    fn pinned_destination_and_header_precedence() {
        let provider = OpenApi::new("https://api.test/v1/")
            .forwarded_headers(&["X-Span", "X-Tag", "Mcp-Method", "Accept-Encoding"])
            .provider(spec())
            .unwrap();
        let mut headers = HeaderMap::new();
        for (name, value) in [
            ("x-span", "previous"),
            ("x-tag", "red"),
            ("x-tag", "green"),
            ("mcp-method", "tools/call"),
            ("accept-encoding", "br"),
            ("x-filtered", "no"),
        ] {
            headers.append(name, HeaderValue::from_static(value));
        }
        let args = json!({"id":"x/y","X-Span":"next","Cookie":"a=1","theme":"dark"});
        let request = provider
            .request(
                &provider.components.tools[0].1,
                args.as_object().unwrap().clone(),
                Some(&headers),
            )
            .unwrap();
        assert_eq!(
            request.url().as_str(),
            "https://api.test/v1/other.test/x%2Fy"
        );
        assert_eq!(request.headers().len(), 4);
        assert_eq!(request.headers()["cookie"], "a=1; theme=dark");
        assert_eq!(request.headers()["x-span"], "next");
        assert_eq!(request.headers().get_all("x-tag").iter().count(), 2);
    }

    #[rstest]
    #[case(json!({}),"Missing required arguments: id")]
    #[case(json!({"id":"x","Host":"elsewhere.test"}),"Header parameter 'Host' is reserved")]
    fn invalid_arguments(#[case] args: Value, #[case] expected: &str) {
        let provider = OpenApi::new("https://api.test").provider(spec()).unwrap();
        assert_eq!(
            provider
                .request(
                    &provider.components.tools[0].1,
                    args.as_object().unwrap().clone(),
                    None
                )
                .unwrap_err(),
            expected
        );
    }

    #[test]
    fn empty_template_segment_does_not_match() {
        let provider = OpenApi::new("https://api.test")
            .route(RouteMap::new(Kind::Template))
            .provider(spec())
            .unwrap();
        let (template, op) = &provider.components.templates[0];
        assert!(
            op.matches(&template.uri_template, "resource://fetch")
                .is_none()
        );
        assert!(
            op.matches("resource://fetch/{other}", "resource://fetch/y")
                .is_none()
        );
        assert!(
            op.matches(&template.uri_template, "resource://fetch/")
                .is_none()
        );
    }

    #[rstest]
    #[case("/../other")]
    #[case("/%2e%2e/other")]
    #[case("https://other.test")]
    #[case("/unfilled/{name}")]
    #[case("/x#fragment")]
    fn bad_operation_path(#[case] path: &str) {
        assert!(route_url(&Url::parse("https://api.test/v1").unwrap(), path).is_err());
    }
}
