//! Expansion for the `#[tool]` attribute.
//!
//! The function is kept as written, minus its parameter attributes, so it
//! stays callable.  Next to it the expansion adds a braced struct of the same
//! name, which lives in the type namespace, and implements `ToolDef` for it.

use proc_macro2::{Span, TokenStream};
use quote::{quote, quote_spanned};
use syn::ext::IdentExt;
use syn::meta::ParseNestedMeta;
use syn::parse::Parser;
use syn::spanned::Spanned;

use crate::crate_path;
use crate::params::{self, Param, ParamKind};

const UNKNOWN_ARGUMENT: &str = "unknown #[tool] argument; expected name, version, description, title, \
     tags, read_only, destructive, idempotent, open_world, ui, icons, output_schema, auth, \
     timeout, task, blocking, or crate";
const NOT_A_PAGE: &str = "an app page must be a ui:// URI";
const DUPLICATE_ARGUMENT: &str = "this #[tool] argument is given more than once";
const FLAG_WITH_VALUE: &str =
    "this #[tool] argument is a flag and takes no value; write it alone to turn it on";
const BLOCKING_ASYNC: &str =
    "#[tool(blocking)] runs a sync function on a blocking thread; remove `blocking` or `async`";

/// Expands `#[tool]`.
pub(crate) fn expand(attr: TokenStream, item: TokenStream) -> syn::Result<TokenStream> {
    let mut options = Options::default();
    syn::meta::parser(|meta| options.parse(&meta)).parse2(attr)?;
    let mut function: syn::ItemFn = syn::parse2(item)?;
    let krate = crate_path::resolve(options.krate.as_ref())?;
    let params = params::parse_params(&mut function.sig)?;
    if let (Some(()), Some(asyncness)) = (options.blocking, function.sig.asyncness) {
        return Err(syn::Error::new(asyncness.span, BLOCKING_ASYNC));
    }

    let ident = &function.sig.ident;
    let vis = &function.vis;
    let name = options
        .name
        .as_ref()
        .map_or_else(|| ident.unraw().to_string(), syn::LitStr::value);
    let description = options
        .description
        .as_ref()
        .map(syn::LitStr::value)
        .or_else(|| params::doc_comment(&function.attrs));
    let ctx = syn::Ident::new("__ctx", Span::call_site());
    let serde_path = crate_path::path_literal(&krate) + "::__private::serde";
    let schemars_path = crate_path::path_literal(&krate) + "::__private::schemars";
    let fields = params
        .iter()
        .filter(|param| param.kind == ParamKind::Argument)
        .map(field);
    let assertions = assertions(&function.sig, &params, &krate);
    let inject = params::inject(&params, &krate, &ctx);
    let call = call(&function.sig, &params, &options, &krate, &ctx);
    let builder = builder(&options, description.as_deref(), &params);

    Ok(quote! {
        #function

        #[allow(non_camel_case_types)]
        #[doc(hidden)]
        #vis struct #ident {}

        impl #krate::tools::ToolDef for #ident {
            fn tool() -> #krate::tools::Tool {
                #assertions
                #[derive(#krate::__private::serde::Deserialize, #krate::__private::schemars::JsonSchema)]
                #[serde(crate = #serde_path)]
                #[schemars(crate = #schemars_path)]
                struct __Args {
                    #(#fields),*
                }
                #krate::tools::Tool::new(#name, |#ctx: #krate::Context, __args: __Args| async move {
                    #inject
                    #call
                })
                #builder
            }
        }
    })
}

/// The arguments of `#[tool(..)]`.  Flags are `Some(())` when present.
#[derive(Default)]
struct Options {
    name: Option<syn::LitStr>,
    version: Option<syn::LitStr>,
    description: Option<syn::LitStr>,
    title: Option<syn::LitStr>,
    tags: Option<Vec<syn::LitStr>>,
    read_only: Option<()>,
    destructive: Option<()>,
    idempotent: Option<()>,
    open_world: Option<()>,
    ui: Option<syn::LitStr>,
    icons: Option<syn::Expr>,
    output_schema: Option<syn::Expr>,
    auth: Option<syn::Expr>,
    timeout: Option<syn::Expr>,
    task: Option<syn::Expr>,
    blocking: Option<()>,
    krate: Option<syn::LitStr>,
}

impl Options {
    fn parse(&mut self, meta: &ParseNestedMeta<'_>) -> syn::Result<()> {
        let key = &meta.path;
        if key.is_ident("name") {
            set(&mut self.name, meta.value()?.parse()?, meta)
        } else if key.is_ident("description") {
            set(&mut self.description, meta.value()?.parse()?, meta)
        } else if key.is_ident("title") {
            set(&mut self.title, meta.value()?.parse()?, meta)
        } else if key.is_ident("version") {
            set(&mut self.version, meta.value()?.parse()?, meta)
        } else if key.is_ident("tags") {
            set(&mut self.tags, tags(meta)?, meta)
        } else if key.is_ident("read_only") {
            set(&mut self.read_only, flag(meta)?, meta)
        } else if key.is_ident("destructive") {
            set(&mut self.destructive, flag(meta)?, meta)
        } else if key.is_ident("idempotent") {
            set(&mut self.idempotent, flag(meta)?, meta)
        } else if key.is_ident("open_world") {
            set(&mut self.open_world, flag(meta)?, meta)
        } else if key.is_ident("ui") {
            set(&mut self.ui, page(meta)?, meta)
        } else if key.is_ident("icons") {
            set(&mut self.icons, meta.value()?.parse()?, meta)
        } else if key.is_ident("output_schema") {
            set(&mut self.output_schema, meta.value()?.parse()?, meta)
        } else if key.is_ident("auth") {
            set(&mut self.auth, meta.value()?.parse()?, meta)
        } else if key.is_ident("timeout") {
            set(&mut self.timeout, meta.value()?.parse()?, meta)
        } else if key.is_ident("task") {
            set(&mut self.task, task(meta)?, meta)
        } else if key.is_ident("blocking") {
            set(&mut self.blocking, flag(meta)?, meta)
        } else if key.is_ident("crate") {
            set(&mut self.krate, meta.value()?.parse()?, meta)
        } else {
            Err(meta.error(UNKNOWN_ARGUMENT))
        }
    }
}

/// Parses `ui = "ui://.."`, which must name a `ui://` page, the check that
/// registering a tool built without the macro makes at run time.
fn page(meta: &ParseNestedMeta<'_>) -> syn::Result<syn::LitStr> {
    let uri: syn::LitStr = meta.value()?.parse()?;
    let scheme = uri.value().get(..5).map(str::to_ascii_lowercase);
    if scheme.as_deref() != Some("ui://") {
        return Err(syn::Error::new(uri.span(), NOT_A_PAGE));
    }
    Ok(uri)
}

/// Parses `task`, which is `task = true`, or `task = EXPR`, any value that
/// converts into a `TaskConfig`.
fn task(meta: &ParseNestedMeta<'_>) -> syn::Result<syn::Expr> {
    if meta.input.peek(syn::Token![=]) {
        return meta.value()?.parse();
    }
    flag(meta)?;
    Ok(syn::parse_quote!(true))
}

/// Checks that a flag such as `read_only` is written alone, without a
/// value, which is how it is turned on.
fn flag(meta: &ParseNestedMeta<'_>) -> syn::Result<()> {
    if meta.input.peek(syn::Token![=]) || meta.input.peek(syn::token::Paren) {
        return Err(meta.error(FLAG_WITH_VALUE));
    }
    Ok(())
}

fn set<T>(slot: &mut Option<T>, value: T, meta: &ParseNestedMeta<'_>) -> syn::Result<()> {
    if slot.replace(value).is_some() {
        return Err(meta.error(DUPLICATE_ARGUMENT));
    }
    Ok(())
}

/// Parses `tags = ["a", "b"]`.
fn tags(meta: &ParseNestedMeta<'_>) -> syn::Result<Vec<syn::LitStr>> {
    let content;
    let value = meta.value()?;
    syn::bracketed!(content in value);
    let tags =
        content.parse_terminated(<syn::LitStr as syn::parse::Parse>::parse, syn::Token![,])?;
    Ok(tags.into_iter().collect())
}

/// Assertions that each argument type is a `ToolArgument` and the return
/// type an `IntoToolResult`, spanned at the user's types so that the
/// traits' messages point at the type at fault rather than at `#[tool]`.
fn assertions(sig: &syn::Signature, params: &[Param], krate: &syn::Path) -> TokenStream {
    let arguments: Vec<TokenStream> = params
        .iter()
        .filter(|param| param.kind == ParamKind::Argument)
        .map(|param| {
            let ty = &param.ty;
            quote_spanned!(ty.span()=> __assert_argument::<#ty>();)
        })
        .collect();
    let arguments = (!arguments.is_empty()).then(|| {
        quote! {
            fn __assert_argument<T: #krate::tools::ToolArgument>() {}
            #(#arguments)*
        }
    });
    let result = match &sig.output {
        syn::ReturnType::Type(_, ty) if !matches!(**ty, syn::Type::ImplTrait(_)) => {
            let assert = quote_spanned!(ty.span()=> __assert_result::<#ty>(););
            Some(quote! {
                fn __assert_result<T: #krate::tools::IntoToolResult>() {}
                #assert
            })
        }
        _ => None,
    };
    quote!(#arguments #result)
}

/// A field of the generated arguments struct, carrying the parameter's doc
/// comment as its schema description and its forwarded attributes.
fn field(param: &Param) -> TokenStream {
    let Param {
        ident,
        ty,
        docs,
        attrs,
        ..
    } = param;
    quote!(#(#[doc = #docs])* #(#attrs)* #ident: #ty)
}

/// The expression that calls the user's function, as a `Result` with
/// `ToolError` so that the injected bindings' `?` has an error type to
/// convert into.  `spawn_blocking` already returns one, and wrapping it
/// again trips clippy's `needless_question_mark` in the user's crate.
fn call(
    sig: &syn::Signature,
    params: &[Param],
    options: &Options,
    krate: &syn::Path,
    ctx: &syn::Ident,
) -> TokenStream {
    let ident = &sig.ident;
    let args = params::call_args(
        params,
        |param| {
            let ident = &param.ident;
            quote!(__args.#ident)
        },
        ctx,
    );
    let call = quote!(#ident(#args));
    match (sig.asyncness, options.blocking) {
        (Some(_), _) => {
            quote!(::core::result::Result::<_, #krate::tools::ToolError>::Ok(#call.await))
        }
        (None, Some(())) => quote!(#krate::__private::spawn_blocking(move || #call).await),
        (None, None) => quote!(::core::result::Result::<_, #krate::tools::ToolError>::Ok(#call)),
    }
}

/// The builder calls after `Tool::new`.
fn builder(options: &Options, description: Option<&str>, params: &[Param]) -> TokenStream {
    let description = description.map(|text| quote!(.description(#text)));
    let state = params::state_requirements(params);
    let version = options
        .version
        .as_ref()
        .map(|version| quote!(.version(#version)));
    let title = options.title.as_ref().map(|title| quote!(.title(#title)));
    let read_only = options.read_only.map(|()| quote!(.read_only(true)));
    let destructive = options.destructive.map(|()| quote!(.destructive(true)));
    let idempotent = options.idempotent.map(|()| quote!(.idempotent(true)));
    let open_world = options.open_world.map(|()| quote!(.open_world(true)));
    let tags = options
        .tags
        .as_ref()
        .map(|tags| quote!(.tags([#(#tags),*])));
    let ui = options.ui.as_ref().map(|uri| quote!(.ui(#uri)));
    let icons = options.icons.as_ref().map(|icons| quote!(.icons(#icons)));
    let output_schema =
        (options.output_schema.as_ref()).map(|schema| quote!(.output_schema(#schema)));
    let auth = options.auth.as_ref().map(|auth| quote!(.auth(#auth)));
    let timeout = options
        .timeout
        .as_ref()
        .map(|limit| quote!(.timeout(#limit)));
    let task = options.task.as_ref().map(|task| quote!(.task(#task)));
    quote! {
        #description #state #version #title #read_only #destructive #idempotent #open_world #tags #ui
        #icons #output_schema #auth #timeout #task
    }
}

#[cfg(test)]
mod tests {
    use super::expand;
    use proc_macro2::TokenStream;
    use quote::quote;

    fn expanded(attr: TokenStream, item: TokenStream) -> String {
        expand(attr, item).unwrap().to_string()
    }

    fn error(attr: TokenStream, item: TokenStream) -> String {
        expand(attr, item).err().unwrap().to_string()
    }

    /// The expansion of a tool `add` with no arguments in the section of the
    /// `ToolDef` impl that follows `Tool::new(..)`, for testing builder calls.
    fn builder_calls(attr: TokenStream, item: TokenStream) -> String {
        let expansion = expanded(attr, item);
        let tail = expansion.rsplit_once("Ok (add ()) })").unwrap().1;
        tail.strip_suffix("} }").unwrap().trim().to_owned()
    }

    #[test]
    fn a_sync_function_expands_to_a_tool_def() {
        assert_eq!(
            expanded(
                quote!(),
                quote! {
                    /// Add two numbers.
                    #[tool]
                    fn add(
                        /// The first addend.
                        a: i64,
                        /// The second addend.
                        b: i64,
                    ) -> i64 {
                        a + b
                    }
                }
            ),
            quote! {
                /// Add two numbers.
                #[tool]
                fn add(a: i64, b: i64,) -> i64 {
                    a + b
                }

                #[allow(non_camel_case_types)]
                #[doc(hidden)]
                struct add {}

                impl ::fastmcp::tools::ToolDef for add {
                    fn tool() -> ::fastmcp::tools::Tool {
                        fn __assert_argument<T: ::fastmcp::tools::ToolArgument>() {}
                        __assert_argument::<i64>();
                        __assert_argument::<i64>();
                        fn __assert_result<T: ::fastmcp::tools::IntoToolResult>() {}
                        __assert_result::<i64>();
                        #[derive(::fastmcp::__private::serde::Deserialize, ::fastmcp::__private::schemars::JsonSchema)]
                        #[serde(crate = "::fastmcp::__private::serde")]
                        #[schemars(crate = "::fastmcp::__private::schemars")]
                        struct __Args {
                            #[doc = " The first addend."]
                            a: i64,
                            #[doc = " The second addend."]
                            b: i64
                        }
                        ::fastmcp::tools::Tool::new("add", |__ctx: ::fastmcp::Context, __args: __Args| async move {
                            ::core::result::Result::<_, ::fastmcp::tools::ToolError>::Ok(add(__args.a, __args.b))
                        })
                        .description("Add two numbers.")
                    }
                }
            }
            .to_string()
        );
    }

    #[test]
    fn an_async_function_with_injected_parameters_expands_to_a_tool_def() {
        assert_eq!(
            expanded(
                quote!(version = "1", title = "Forecast", read_only, tags = ["weather"]),
                quote! {
                    pub async fn forecast(
                        ctx: Context,
                        State(_db): State<Db>,
                        city: String,
                        #[serde(default = "default_units")] units: Units,
                    ) -> Result<Json<Forecast>, ToolError> {
                        todo!()
                    }
                }
            ),
            quote! {
                pub async fn forecast(
                    ctx: Context,
                    State(_db): State<Db>,
                    city: String,
                    units: Units,
                ) -> Result<Json<Forecast>, ToolError> {
                    todo!()
                }

                #[allow(non_camel_case_types)]
                #[doc(hidden)]
                pub struct forecast {}

                impl ::fastmcp::tools::ToolDef for forecast {
                    fn tool() -> ::fastmcp::tools::Tool {
                        fn __assert_argument<T: ::fastmcp::tools::ToolArgument>() {}
                        __assert_argument::<String>();
                        __assert_argument::<Units>();
                        fn __assert_result<T: ::fastmcp::tools::IntoToolResult>() {}
                        __assert_result::<Result<Json<Forecast>, ToolError> >();
                        #[derive(::fastmcp::__private::serde::Deserialize, ::fastmcp::__private::schemars::JsonSchema)]
                        #[serde(crate = "::fastmcp::__private::serde")]
                        #[schemars(crate = "::fastmcp::__private::schemars")]
                        struct __Args {
                            city: String,
                            #[serde(default = "default_units")] units: Units
                        }
                        ::fastmcp::tools::Tool::new("forecast", |__ctx: ::fastmcp::Context, __args: __Args| async move {
                            fn __assert_injected<T: ::fastmcp::Injected>() {}
                            __assert_injected::<Context>();
                            __assert_injected::<State<Db> >();
                            let __param1: State<Db> = ::fastmcp::__private::state(&__ctx)?;
                            ::core::result::Result::<_, ::fastmcp::tools::ToolError>::Ok(
                                forecast(__ctx.clone(), __param1, __args.city, __args.units).await
                            )
                        })
                        .requires_state::<Db>()
                        .version("1").title("Forecast")
                        .read_only(true)
                        .tags(["weather"])
                    }
                }
            }
            .to_string()
        );
    }

    #[test]
    fn a_blocking_function_runs_on_a_blocking_thread() {
        let expansion = expanded(
            quote!(blocking),
            quote!(
                fn hash(ctx: &Context, data: String) -> String {
                    data
                }
            ),
        );

        assert!(
            expansion.contains(
                &quote!(async move {
                    fn __assert_injected<T: ::fastmcp::Injected>() {}
                    __assert_injected::<&Context>();
                    ::fastmcp::__private::spawn_blocking(move || hash(&__ctx, __args.data)).await
                })
                .to_string()
            )
        );
    }

    #[test]
    fn the_crate_override_sets_every_path() {
        let expansion = expanded(
            quote!(crate = "my::fm"),
            quote!(
                fn ping() {}
            ),
        );

        assert_eq!(
            (
                expansion.contains(":: fastmcp"),
                expansion.contains("impl my :: fm :: tools :: ToolDef for ping"),
                expansion.contains("# [serde (crate = \"my::fm::__private::serde\")]"),
            ),
            (false, true, true)
        );
    }

    #[test]
    fn an_impl_trait_result_is_not_asserted() {
        assert!(
            !expanded(
                quote!(),
                quote!(
                    fn add() -> impl IntoToolResult {}
                )
            )
            .contains("__assert_result")
        );
    }

    #[test]
    fn a_tool_without_docs_has_no_description() {
        assert_eq!(
            builder_calls(
                quote!(),
                quote!(
                    fn add() {}
                )
            ),
            ""
        );
    }

    #[test]
    fn name_and_description_override_the_function() {
        let expansion = expanded(
            quote!(name = "sum", description = "Sum two numbers."),
            quote!(
                /// Add two numbers.
                fn add() {}
            ),
        );

        assert_eq!(
            (
                expansion.contains("Tool :: new (\"sum\""),
                expansion.contains(". description (\"Sum two numbers.\")"),
                expansion.contains("struct add { }"),
            ),
            (true, true, true)
        );
    }

    #[test]
    fn a_raw_identifier_names_the_tool_without_its_prefix() {
        assert!(
            expanded(
                quote!(),
                quote!(
                    fn r#match() {}
                )
            )
            .contains("Tool :: new (\"match\"")
        );
    }

    #[test]
    fn annotation_flags_become_builder_calls() {
        assert_eq!(
            builder_calls(
                quote!(
                    destructive,
                    idempotent,
                    open_world,
                    ui = "ui://weather/dashboard"
                ),
                quote!(
                    fn add() {}
                )
            ),
            quote!(
                .destructive(true)
                .idempotent(true)
                .open_world(true)
                .ui("ui://weather/dashboard")
            )
            .to_string()
        );
    }

    #[test]
    fn expression_arguments_become_builder_calls() {
        assert_eq!(
            builder_calls(
                quote!(
                    timeout = Duration::from_secs(5),
                    auth = require_scopes(["admin"]),
                    output_schema = json!({ "type": "object" }),
                    icons = [Icon::new("https://a.example/i.png")]
                ),
                quote!(
                    fn add() {}
                )
            ),
            quote!(
                .icons([Icon::new("https://a.example/i.png")])
                .output_schema(json!({ "type": "object" }))
                .auth(require_scopes(["admin"]))
                .timeout(Duration::from_secs(5))
            )
            .to_string()
        );
    }

    #[test]
    fn task_alone_makes_calls_optional_tasks() {
        assert_eq!(
            builder_calls(
                quote!(task),
                quote!(
                    fn add() {}
                )
            ),
            quote!(.task(true)).to_string()
        );
    }

    #[test]
    fn task_takes_a_config() {
        assert_eq!(
            builder_calls(
                quote!(task = TaskConfig::required()),
                quote!(
                    fn add() {}
                )
            ),
            quote!(.task(TaskConfig::required())).to_string()
        );
    }

    #[test]
    fn task_takes_no_parenthesized_value() {
        assert_eq!(
            error(
                quote!(task(required)),
                quote!(
                    fn add() {}
                )
            ),
            "this #[tool] argument is a flag and takes no value; write it alone to turn it on"
        );
    }

    #[test]
    fn an_app_page_must_be_a_ui_uri() {
        assert_eq!(
            error(
                quote!(ui = "https://a.example/page"),
                quote!(
                    fn add() {}
                )
            ),
            "an app page must be a ui:// URI"
        );
    }

    #[test]
    fn an_app_page_must_be_a_string() {
        assert_eq!(
            error(
                quote!(ui = page),
                quote!(
                    fn add() {}
                )
            ),
            "expected string literal"
        );
    }

    #[test]
    fn several_tags_become_one_call() {
        assert_eq!(
            builder_calls(
                quote!(tags = ["a", "b",]),
                quote!(
                    fn add() {}
                )
            ),
            quote!(.tags(["a", "b"])).to_string()
        );
    }

    #[test]
    fn an_arg_parameter_named_context_is_a_field() {
        let expansion = expanded(
            quote!(),
            quote!(
                fn lookup(#[arg] context: Context) {}
            ),
        );

        assert_eq!(
            (
                expansion.contains("struct __Args { context : Context }"),
                expansion.contains("__assert_injected"),
            ),
            (true, false)
        );
    }

    #[test]
    fn an_unknown_argument_is_rejected() {
        assert!(
            error(
                quote!(hidden),
                quote!(
                    fn add() {}
                )
            )
            .starts_with("unknown #[tool] argument")
        );
    }

    #[test]
    fn a_repeated_argument_is_rejected() {
        assert_eq!(
            error(
                quote!(read_only, read_only),
                quote!(
                    fn add() {}
                )
            ),
            "this #[tool] argument is given more than once"
        );
    }

    #[test]
    fn a_name_must_be_a_string() {
        assert_eq!(
            error(
                quote!(name = 5),
                quote!(
                    fn add() {}
                )
            ),
            "expected string literal"
        );
    }

    #[test]
    fn tags_must_be_a_list_of_strings() {
        assert_eq!(
            error(
                quote!(tags = "weather"),
                quote!(
                    fn add() {}
                )
            ),
            "expected square brackets"
        );
    }

    #[test]
    fn a_flag_takes_no_value() {
        assert_eq!(
            error(
                quote!(read_only = true),
                quote!(
                    fn add() {}
                )
            ),
            "this #[tool] argument is a flag and takes no value; write it alone to turn it on"
        );
    }

    #[test]
    fn a_flag_takes_no_arguments() {
        assert_eq!(
            error(
                quote!(blocking(true)),
                quote!(
                    fn add() {}
                )
            ),
            "this #[tool] argument is a flag and takes no value; write it alone to turn it on"
        );
    }

    #[test]
    fn the_crate_override_must_be_a_path() {
        assert_eq!(
            error(
                quote!(crate = "a b"),
                quote!(
                    fn add() {}
                )
            ),
            "unexpected token"
        );
    }

    #[test]
    fn only_a_function_can_be_a_tool() {
        assert_eq!(
            error(
                quote!(),
                quote!(
                    struct Add;
                )
            ),
            "expected `fn`"
        );
    }

    #[test]
    fn a_parameter_error_is_reported() {
        assert!(
            error(
                quote!(),
                quote!(
                    fn add<T>(a: T) {}
                )
            )
            .starts_with("a generic function cannot be")
        );
    }

    #[test]
    fn blocking_rejects_an_async_function() {
        assert!(
            error(
                quote!(blocking),
                quote!(
                    async fn add() {}
                )
            )
            .starts_with("#[tool(blocking)] runs a sync function")
        );
    }
}
