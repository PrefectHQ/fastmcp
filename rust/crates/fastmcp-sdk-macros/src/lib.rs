//! Procedural macros for [`fastmcp-sdk`](https://github.com/PrefectHQ/fastmcp/tree/main/rust).
//!
//! Use these through the `fastmcp` library crate, which re-exports them.
//!
//! Each `#[proc_macro_attribute]` here is a thin entry point that converts
//! between `proc_macro` and `proc_macro2` token streams and calls an
//! expansion function in a submodule.  The `proc_macro` API only works inside
//! the compiler, so unit tests and coverage reach the expansion functions and
//! not these entry points; the coverage run excludes this file.

use proc_macro::TokenStream;

mod crate_path;
mod params;
mod per_argument;
mod prompt;
mod resource;
mod tool;
#[expect(
    unreachable_pub,
    reason = "the module is a copy of the library's, where `Part` is public"
)]
mod uri_template;

/// Turns a function into an MCP tool.
///
/// The function keeps its name and signature, so other code can still call
/// it, and the macro adds a type of the same name that `tools![name]`
/// registers.  The tool's name is the function's name, its description is
/// the doc comment, and each parameter's doc comment describes that
/// argument in the input schema, which schemars builds from the parameter
/// types.  A parameter of type `Context`, `&Context`, or `State<T>` is
/// filled in by fastmcp instead of read from the arguments; mark a
/// parameter `#[arg]` to make a type with one of those names an argument.
/// `#[serde(..)]` and `#[schemars(..)]` on a parameter apply to that field
/// of the arguments.  `#[cfg]` and `#[cfg_attr]` cannot go on a parameter.
///
/// The function may be `async` and may return any type that implements
/// `fastmcp::tools::IntoToolResult`, or a `Result` of one with an error that
/// converts into `fastmcp::tools::ToolError`.
///
/// Arguments, all optional:
///
/// - `name = ".."`, `description = ".."`, and `title = ".."` replace the
///   defaults.
/// - `version = ".."` registers one version of the tool.
/// - `tags = ["..", ..]` adds tags, sent as `_meta.fastmcp.tags`.
/// - `read_only`, `destructive`, `idempotent`, and `open_world` set the
///   annotations of the same names.
/// - `ui = "ui://.."` links the tool to an MCP Apps page; a URI in any
///   other scheme is a compile error.
/// - `icons = EXPR`, `output_schema = EXPR`, `auth = EXPR`, and
///   `timeout = EXPR` pass the expression to the `Tool` builder method of
///   the same name, such as `icons = [Icon::new("https://..")]` or
///   `output_schema = json!({ "type": "object" })`.
/// - `task` runs the tool's calls as background tasks when the client asks,
///   and `task = EXPR` takes any value that converts into
///   `fastmcp::tools::TaskConfig`, such as `TaskConfig::required()`.  The
///   server needs the tasks extension from the `fastmcp-sdk-tasks` crate.
/// - `blocking` runs a synchronous function on tokio's blocking thread pool.
/// - `crate = ".."` names the path to the `fastmcp` crate, when the macro
///   cannot find it in `Cargo.toml`, such as when it comes through another
///   crate that re-exports it.
///
/// `docs/tools.md` in the repository has examples of each.
#[proc_macro_attribute]
pub fn tool(attr: TokenStream, item: TokenStream) -> TokenStream {
    finish(&attr.clone().into(), tool::expand(attr.into(), item.into()))
}

/// Turns a function into an MCP resource, or into a resource template when
/// its URI has variables.
///
/// The first argument is the URI.  A `{name}` variable matches one path
/// segment and a `{name*}` variable matches the rest of the URI, `/`
/// included; each variable must be a parameter of the function, parsed from
/// the URI with `FromStr`.  Each value is percent-decoded and then screened
/// for path traversal: a value whose `..` segments climb above its start is
/// rejected, and so is a `{name}` value that contains `/`, unless the
/// variable is listed in `allow_traversal`.  `Context`, `&Context`, and `State<T>` parameters are
/// filled in by fastmcp.  The function may be `async` and may return any
/// type that implements `fastmcp::resources::IntoResourceResult`, or a
/// `Result` of one.  Register it with `resources![name]`.
///
/// Arguments after the URI, all optional: `name = ".."`,
/// `description = ".."`, `title = ".."`, `mime_type = ".."`,
/// `version = ".."`, `tags = ["..", ..]`, `allow_traversal = ["variable", ..]`,
/// `icons = EXPR`, `auth = EXPR`, `complete(variable = EXPR, ..)`, and
/// `crate = ".."`.  `icons` and `auth` pass the expression to the
/// `Resource` builder method of the same name, and `complete` calls
/// `Resource::complete("variable", EXPR)` for each template variable it
/// names; naming a variable the URI template does not have is a compile
/// error.  The default name is the function's name and the default
/// description is its doc comment.
///
/// `docs/resources.md` in the repository has examples of each.
#[proc_macro_attribute]
pub fn resource(attr: TokenStream, item: TokenStream) -> TokenStream {
    finish(
        &attr.clone().into(),
        resource::expand(attr.into(), item.into()),
    )
}

/// Turns a function into an MCP prompt.
///
/// Each parameter is a prompt argument, described by its doc comment; an
/// `Option<T>` parameter is optional.  `Context`, `&Context`, and
/// `State<T>` parameters are filled in by fastmcp.  The function may be
/// `async` and may return any type that implements
/// `fastmcp::prompts::IntoPromptResult`, such as a `Vec<Message>`, or a
/// `Result` of one.  Register it with `prompts![name]`.
///
/// Arguments, all optional: `name = ".."`, `description = ".."`,
/// `title = ".."`, `version = ".."`, `tags = ["..", ..]`, `icons = EXPR`, `auth = EXPR`,
/// `complete(argument = EXPR, ..)`, `argument_titles(argument = "..", ..)`,
/// and `crate = ".."`.  `icons` and `auth` pass the expression to the
/// `Prompt` builder method of the same name.  `complete` calls
/// `Prompt::complete("argument", EXPR)` and `argument_titles` calls
/// `Prompt::argument_title("argument", "..")` for each argument they
/// name; naming a parameter that is not a prompt argument is a compile
/// error.  The default
/// name is the function's name and the default description is its doc
/// comment.
///
/// `docs/prompts.md` in the repository has examples of each.
#[proc_macro_attribute]
pub fn prompt(attr: TokenStream, item: TokenStream) -> TokenStream {
    finish(
        &attr.clone().into(),
        prompt::expand(attr.into(), item.into()),
    )
}

/// The expansion, or its error, followed by an error that names
/// `crate = ".."` when the calling package does not list fastmcp-sdk and the
/// attribute does not say where to find it.
fn finish(
    attr: &proc_macro2::TokenStream,
    expanded: syn::Result<proc_macro2::TokenStream>,
) -> TokenStream {
    let mut tokens = expanded.unwrap_or_else(syn::Error::into_compile_error);
    if !crate_path::names_crate(attr) {
        tokens.extend(crate_path::missing_dependency().map(syn::Error::into_compile_error));
    }
    tokens.into()
}
