//! [`ArgTransform`]: how a tool transform changes one argument.

use std::{fmt, sync::Arc};

use serde_json::Value;

use crate::protocol::JsonObject;

/// A function that makes a hidden argument's value on each call.
pub(super) type DefaultFactory = Arc<dyn Fn() -> Value + Send + Sync>;

/// How a [`ToolTransform`](super::ToolTransform) changes one argument of a
/// tool, Python `FastMCP`'s `ArgTransform`.  Each setting left unset keeps
/// what the argument has.
///
/// ```
/// use fastmcp::transforms::ArgTransform;
/// use serde_json::json;
///
/// // Clients give `q` as `query`, and the tool always gets `debug: false`.
/// let query = ArgTransform::new().name("query").description("What to look for.");
/// let debug = ArgTransform::new().hide().default(json!(false));
/// # drop((query, debug));
/// ```
#[derive(Clone, Default)]
pub struct ArgTransform {
    pub(super) name: Option<String>,
    pub(super) description: Option<String>,
    pub(super) default: Option<Value>,
    pub(super) default_factory: Option<DefaultFactory>,
    pub(super) schema: Option<JsonObject>,
    pub(super) hide: bool,
    pub(super) required: bool,
    pub(super) examples: Option<Value>,
}

impl fmt::Debug for ArgTransform {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("ArgTransform")
            .field("name", &self.name)
            .field("description", &self.description)
            .field("default", &self.default)
            .field("default_factory", &self.default_factory.is_some())
            .field("schema", &self.schema)
            .field("hide", &self.hide)
            .field("required", &self.required)
            .field("examples", &self.examples)
            .finish()
    }
}

impl ArgTransform {
    /// A transform that changes nothing yet.
    pub fn new() -> Self {
        <Self as Default>::default()
    }

    /// The name clients give the argument by.  The tool still gets it by
    /// its own name.
    #[must_use]
    pub fn name(mut self, name: impl Into<String>) -> Self {
        self.name = Some(name.into());
        self
    }

    /// The argument's description, in place of its own.
    #[must_use]
    pub fn description(mut self, description: impl Into<String>) -> Self {
        self.description = Some(description.into());
        self
    }

    /// Makes the argument optional with `value` as its default, which the
    /// tool gets when a client leaves the argument out.  With
    /// [`hide`](Self::hide), the tool gets `value` on every call.
    #[must_use]
    pub fn default(mut self, value: Value) -> Self {
        self.default = Some(value);
        self
    }

    /// Makes the value of a hidden argument on every call, such as a
    /// request ID.  It needs [`hide`](Self::hide), because a schema cannot
    /// show a value made per call.
    #[must_use]
    pub fn default_factory(mut self, factory: impl Fn() -> Value + Send + Sync + 'static) -> Self {
        self.default_factory = Some(Arc::new(factory));
        self
    }

    /// The argument's JSON schema, in place of its own type.  The
    /// argument keeps its title, description, default, examples, and `x-`
    /// annotations; `$defs` in `schema` move to the tool's schema.
    #[must_use]
    pub fn schema(mut self, schema: JsonObject) -> Self {
        self.schema = Some(schema);
        self
    }

    /// Leaves the argument out of the tool's schema.  The tool gets the
    /// [`default`](Self::default) or the
    /// [`default_factory`](Self::default_factory)'s value, or else its own
    /// default for the argument.
    #[must_use]
    pub fn hide(mut self) -> Self {
        self.hide = true;
        self
    }

    /// Makes clients give the argument, dropping its default.
    #[must_use]
    pub fn required(mut self) -> Self {
        self.required = true;
        self
    }

    /// The argument's examples, in place of its own.
    #[must_use]
    pub fn examples(mut self, examples: Value) -> Self {
        self.examples = Some(examples);
        self
    }

    /// Why the settings contradict each other, in Python's words, or
    /// `None` when they do not.
    pub(super) fn contradiction(&self) -> Option<&'static str> {
        let has_default = self.default.is_some();
        let has_factory = self.default_factory.is_some();
        if has_default && has_factory {
            return Some("cannot set both default and default_factory");
        }
        if has_factory && !self.hide {
            return Some(
                "default_factory can only be used with hide, since a schema cannot show it",
            );
        }
        if self.required && (has_default || has_factory) {
            return Some("a required argument cannot have a default");
        }
        if self.hide && self.required {
            return Some("a hidden argument cannot be required, since clients cannot give it");
        }
        None
    }

    /// The value the tool gets for the argument when it is hidden, if the
    /// transform gives one.
    pub(super) fn hidden_value(&self) -> Option<Value> {
        match (&self.default, &self.default_factory) {
            (Some(value), _) => Some(value.clone()),
            (None, Some(factory)) => Some(factory()),
            (None, None) => None,
        }
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::json;

    use super::ArgTransform;

    #[rstest]
    #[case::fine(ArgTransform::new().name("x"), None)]
    #[case::both_defaults(
        ArgTransform::new().hide().default(json!(1)).default_factory(serde_json::Value::default),
        Some("cannot set both default and default_factory")
    )]
    #[case::factory_shown(
        ArgTransform::new().default_factory(serde_json::Value::default),
        Some("default_factory can only be used with hide, since a schema cannot show it")
    )]
    #[case::required_default(
        ArgTransform::new().required().default(json!(1)),
        Some("a required argument cannot have a default")
    )]
    #[case::hidden_required(
        ArgTransform::new().hide().required(),
        Some("a hidden argument cannot be required, since clients cannot give it")
    )]
    fn contradictions_are_named(#[case] arg: ArgTransform, #[case] reason: Option<&str>) {
        assert_eq!(arg.contradiction(), reason);
    }

    #[test]
    fn debug_shows_whether_a_factory_is_set() {
        let shown = format!(
            "{:?}",
            ArgTransform::new()
                .hide()
                .default_factory(serde_json::Value::default)
        );

        assert!(shown.contains("default_factory: true"), "{shown}");
    }
}
