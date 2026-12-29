//! Request body encodings.
use super::{Body, request::scalar};
use reqwest::{
    Request,
    header::{CONTENT_TYPE, HeaderValue},
};
use serde_json::{Map, Value};
use std::{collections::BTreeMap, fmt::Write};

fn accepts_null(root: &Value, schema: &Value) -> bool {
    nullable(root, schema, 64, &mut BTreeMap::new())
}

// A recursive reference cannot establish nullability by itself. Seed its
// result before visiting the target, then share that result across branches.
fn nullable<'a>(
    root: &'a Value,
    s: &'a Value,
    depth: u8,
    seen: &mut BTreeMap<&'a str, bool>,
) -> bool {
    if depth == 0 || s == false {
        return false;
    }
    if let Some(reference) = s["$ref"].as_str() {
        let accepted = if let Some(previous) = seen.get(reference) {
            *previous
        } else {
            seen.insert(reference, false);
            let accepted = reference
                .strip_prefix('#')
                .and_then(|path| root.pointer(path))
                .is_some_and(|target| nullable(root, target, depth - 1, seen));
            seen.insert(reference, accepted);
            accepted
        };
        if !accepted {
            return false;
        }
    }
    let mut accepts = |v: &'a Value| nullable(root, v, depth - 1, seen);
    s.get("type").is_none_or(|t| {
        t == "null"
            || t.as_array()
                .is_some_and(|ts| ts.iter().any(|v| v == "null"))
    }) && s["enum"]
        .as_array()
        .is_none_or(|vs| vs.contains(&Value::Null))
        && s.get("const").is_none_or(Value::is_null)
        && s["allOf"]
            .as_array()
            .is_none_or(|all| all.iter().all(&mut accepts))
        && s["anyOf"]
            .as_array()
            .is_none_or(|any| any.iter().any(&mut accepts))
        && !s.get("not").is_some_and(accepts)
}

fn media_type(media: &str) -> String {
    media
        .split(';')
        .next()
        .unwrap_or_default()
        .trim()
        .to_ascii_lowercase()
}

impl Body {
    pub(super) fn is_json(&self) -> bool {
        let media = media_type(&self.media);
        media == "application/json" || media.ends_with("+json")
    }

    fn value(&self, mut args: Map<String, Value>) -> Option<Value> {
        if let Some(name) = &self.whole {
            return args.remove(name).filter(|v| {
                !v.is_null() || (self.is_json() && accepts_null(&self.schema, &self.schema))
            });
        }
        let extra = &self.schema["additionalProperties"];
        args.retain(|key, v| {
            let field = self.schema["properties"].get(key).or_else(|| {
                (self.is_json() && (extra == true || extra.is_object())).then_some(extra)
            });
            field.is_some_and(|s| !v.is_null() || (self.is_json() && accepts_null(&self.schema, s)))
        });
        (!args.is_empty() || (self.required && self.is_json())).then_some(Value::Object(args))
    }

    pub(super) fn write(
        &self,
        request: &mut Request,
        args: Map<String, Value>,
    ) -> Result<(), String> {
        let Some(value) = self.value(args) else {
            return Ok(());
        };
        let mut media = self.media.clone();
        let content = match (media_type(&media).as_str(), &value) {
            ("application/x-www-form-urlencoded", Value::Object(fields)) => {
                self.form(fields).into_bytes()
            }
            ("multipart/form-data", Value::Object(fields)) => {
                let boundary = uuid::Uuid::new_v4().simple().to_string();
                media = format!("multipart/form-data; boundary={boundary}");
                self.multipart(fields, &boundary).into_bytes()
            }
            _ if self.is_json() || value.is_object() || value.is_array() => {
                value.to_string().into_bytes()
            }
            _ if latin1(&media) => scalar(&value)
                .chars()
                .map(|c| {
                    u8::try_from(c)
                        .map_err(|_| format!("the body has '{c}', which iso-8859-1 cannot encode"))
                })
                .collect::<Result<_, _>>()?,
            _ => scalar(&value).into_bytes(),
        };
        request.headers_mut().insert(
            CONTENT_TYPE,
            HeaderValue::try_from(media).map_err(|_| "invalid body media type")?,
        );
        *request.body_mut() = Some(content.into());
        Ok(())
    }

    fn form(&self, fields: &Map<String, Value>) -> String {
        let mut data = url::form_urlencoded::Serializer::new(String::new());
        for (key, value) in fields {
            if self.encoding[key]["contentType"]
                .as_str()
                .is_some_and(|t| media_type(t) == "application/json")
            {
                data.append_pair(key, &value.to_string());
            } else if let Some(items) = value.as_array().filter(|a| !a.iter().any(Value::is_object))
            {
                for item in items {
                    data.append_pair(key, &scalar(item));
                }
            } else {
                data.append_pair(key, &scalar(value));
            }
        }
        data.finish()
    }

    fn multipart(&self, fields: &Map<String, Value>, boundary: &str) -> String {
        let mut body = String::new();
        for (key, value) in fields {
            let encoding = &self.encoding[key];
            let repeat = encoding["explode"] != false
                && encoding["style"].as_str().is_none_or(|s| s == "form")
                && encoding["contentType"]
                    .as_str()
                    .is_none_or(|t| media_type(t) == "text/plain");
            let values = value
                .as_array()
                .filter(|a| repeat && a.iter().all(Value::is_string))
                .map_or(std::slice::from_ref(value), Vec::as_slice);
            let name = key
                .replace('\r', "%0D")
                .replace('\n', "%0A")
                .replace('"', "%22");
            for item in values {
                let _ = write!(
                    body,
                    "--{boundary}\r\nContent-Disposition: form-data; name=\"{name}\"\r\n\r\n{}\r\n",
                    scalar(item)
                );
            }
        }
        let _ = write!(body, "--{boundary}--\r\n");
        body
    }
}

pub(super) fn latin1(media: &str) -> bool {
    media
        .split(';')
        .skip(1)
        .filter_map(|p| p.split_once('='))
        .any(|(k, v)| {
            k.trim().eq_ignore_ascii_case("charset")
                && matches!(
                    v.trim().trim_matches('"').to_ascii_lowercase().as_str(),
                    "iso-8859-1" | "latin-1" | "latin1"
                )
        })
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn recursive_branches_do_not_repeat_work() {
        let reference = json!({"$ref":"#/$defs/A"});
        let root = json!({"$defs":{"A":{"anyOf":[reference,reference,reference]}}});
        assert!(!accepts_null(&root, &reference));
    }

    #[rstest::rstest]
    #[case("Application/JSON",json!("hello"),br#""hello""#)]
    #[case("Application/Vnd.Api+JSON ; charset=UTF-8", Value::Null, b"null")]
    #[case("Application/X-Www-Form-Urlencoded ; charset=UTF-8",json!({"title":"hello world"}),b"title=hello+world")]
    fn media_names_are_case_insensitive(
        #[case] media: &str,
        #[case] value: Value,
        #[case] expected: &[u8],
    ) {
        let body = Body {
            media: media.into(),
            whole: Some("body".into()),
            schema: json!({}),
            required: true,
            encoding: Value::Null,
        };
        let mut request = Request::new(reqwest::Method::POST, "https://api.test".parse().unwrap());
        body.write(&mut request, Map::from_iter([("body".to_owned(), value)]))
            .unwrap();
        assert_eq!(
            request.body().and_then(reqwest::Body::as_bytes),
            Some(expected)
        );
        assert_eq!(request.headers()["content-type"], media);
    }

    #[test]
    fn recursive_schema_can_still_allow_null_explicitly() {
        let reference = json!({"$ref":"#/$defs/A"});
        let root = json!({"$defs":{"A":{"anyOf":[reference,false,{"type":"null"}]}}});
        assert!(accepts_null(&root, &reference));
    }

    #[test]
    fn circular_null_check_is_bounded() {
        let root = json!({"$defs":{"A":{"$ref":"#/$defs/A"}}});
        assert!(!accepts_null(&root, &root["$defs"]["A"]));
    }
}
