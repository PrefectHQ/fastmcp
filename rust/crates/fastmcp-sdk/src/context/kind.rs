//! The kinds of request a [`Context`](crate::Context) serves.

/// The kind of request a context serves, from its JSON-RPC method: each
/// request the server answers, and `Custom` for the methods extensions
/// serve.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
#[non_exhaustive]
pub enum RequestKind {
    /// `tools/list`.
    ListTools,
    /// `tools/call`.
    CallTool,
    /// `resources/list`.
    ListResources,
    /// `resources/templates/list`.
    ListResourceTemplates,
    /// `resources/read`.
    ReadResource,
    /// `prompts/list`.
    ListPrompts,
    /// `prompts/get`.
    GetPrompt,
    /// `completion/complete`.
    Complete,
    /// `subscriptions/listen`.
    Listen,
    /// `skills/list`.
    ListSkills,
    /// `skills/get`.
    GetSkill,
    /// `tasks/get`.
    GetTask,
    /// `tasks/update`.
    UpdateTask,
    /// `tasks/cancel`.
    CancelTask,
    /// A method an extension serves that the protocol does not define.
    Custom,
}

impl RequestKind {
    /// The kind of a request for `method`.
    pub fn of(method: &str) -> Self {
        match method {
            "tools/list" => Self::ListTools,
            "tools/call" => Self::CallTool,
            "resources/list" => Self::ListResources,
            "resources/templates/list" => Self::ListResourceTemplates,
            "resources/read" => Self::ReadResource,
            "prompts/list" => Self::ListPrompts,
            "prompts/get" => Self::GetPrompt,
            "completion/complete" => Self::Complete,
            "subscriptions/listen" => Self::Listen,
            "skills/list" => Self::ListSkills,
            "skills/get" => Self::GetSkill,
            "tasks/get" => Self::GetTask,
            "tasks/update" => Self::UpdateTask,
            "tasks/cancel" => Self::CancelTask,
            _ => Self::Custom,
        }
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::RequestKind;

    #[rstest]
    #[case("tools/list", RequestKind::ListTools)]
    #[case("tools/call", RequestKind::CallTool)]
    #[case("resources/list", RequestKind::ListResources)]
    #[case("resources/templates/list", RequestKind::ListResourceTemplates)]
    #[case("resources/read", RequestKind::ReadResource)]
    #[case("prompts/list", RequestKind::ListPrompts)]
    #[case("prompts/get", RequestKind::GetPrompt)]
    #[case("completion/complete", RequestKind::Complete)]
    #[case("subscriptions/listen", RequestKind::Listen)]
    #[case("skills/list", RequestKind::ListSkills)]
    #[case("skills/get", RequestKind::GetSkill)]
    #[case("tasks/get", RequestKind::GetTask)]
    #[case("tasks/update", RequestKind::UpdateTask)]
    #[case("tasks/cancel", RequestKind::CancelTask)]
    #[case("events/list", RequestKind::Custom)]
    fn each_method_has_its_kind(#[case] method: &str, #[case] kind: RequestKind) {
        assert_eq!(RequestKind::of(method), kind);
    }
}
