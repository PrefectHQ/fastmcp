//! The examples in `docs/` and the README, compiled and run as doctests.
//!
//! Each item includes one page, so `cargo test --doc` compiles every `rust`
//! block on it.  A block marked `no_run` starts a server and is only
//! compiled; every other block runs.

#[doc = include_str!("../../../README.md")]
struct Readme;

#[doc = include_str!("../../../docs/quickstart.md")]
struct Quickstart;

#[doc = include_str!("../../../docs/tools.md")]
struct Tools;

#[doc = include_str!("../../../docs/resources.md")]
struct Resources;

#[doc = include_str!("../../../docs/prompts.md")]
struct Prompts;

#[doc = include_str!("../../../docs/completion.md")]
struct Completion;

#[doc = include_str!("../../../docs/skills.md")]
struct Skills;

#[doc = include_str!("../../../docs/context.md")]
struct Context;

#[doc = include_str!("../../../docs/elicitation.md")]
struct Elicitation;

#[doc = include_str!("../../../docs/apps.md")]
struct Apps;

#[doc = include_str!("../../../docs/middleware.md")]
struct Middleware;

#[doc = include_str!("../../../docs/builtin-middleware.md")]
struct BuiltinMiddleware;

#[doc = include_str!("../../../docs/composition.md")]
struct Composition;

#[cfg(feature = "proxy")]
#[doc = include_str!("../../../docs/proxy.md")]
struct Proxy;

#[doc = include_str!("../../../docs/versions.md")]
struct Versions;

#[doc = include_str!("../../../docs/transforms.md")]
struct Transforms;

#[doc = include_str!("../../../docs/visibility.md")]
struct Visibility;

#[doc = include_str!("../../../docs/sessions.md")]
struct Sessions;

#[doc = include_str!("../../../docs/running.md")]
struct Running;

#[doc = include_str!("../../../docs/auth-checks.md")]
struct AuthChecks;

#[doc = include_str!("../../../docs/server-cards.md")]
struct ServerCards;

#[doc = include_str!("../../../docs/manifest.md")]
struct Manifest;

#[doc = include_str!("../../../docs/storage.md")]
struct Storage;

#[doc = include_str!("../../../docs/client.md")]
struct Client;

#[doc = include_str!("../../../docs/testing.md")]
struct Testing;

#[doc = include_str!("../../../docs/protocol.md")]
struct Protocol;
