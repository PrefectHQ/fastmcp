//! Expansion for the `#[prompt]` attribute.
//!
//! As with `#[tool]`, the function is kept as written, minus its parameter
//! attributes, and a braced struct of the same name implements `PromptDef`.

use proc_macro2::{Span, TokenStream};
use quote::quote;
use syn::ext::IdentExt;
use syn::meta::ParseNestedMeta;
use syn::parse::Parser;

use crate::crate_path;
use crate::params::{self, Param, ParamKind};
use crate::per_argument::{self, Entry};

const UNKNOWN_ARGUMENT: &str = "unknown #[prompt] argument; expected name, version, description, title, tags, icons, auth, \
     complete, argument_titles, or crate";
const UNKNOWN_COMPLETED: &str = "complete names an argument that the prompt does not have";
const UNKNOWN_TITLED: &str = "argument_titles names an argument that the prompt does not have";
const DUPLICATE_ARGUMENT: &str = "this #[prompt] argument is given more than once";

/// Expands `#[prompt]`.
pub(crate) fn expand(attr: TokenStream, item: TokenStream) -> syn::Result<TokenStream> {
    let mut options = Options::default();
    syn::meta::parser(|meta| options.parse(&meta)).parse2(attr)?;
    let mut function: syn::ItemFn = syn::parse2(item)?;
    let krate = crate_path::resolve(options.krate.as_ref())?;
    let params = params::parse_params(&mut function.sig)?;
    params::reject_field_attributes(&params)?;
    let arguments: Vec<String> = params
        .iter()
        .filter(|param| param.kind == ParamKind::Argument)
        .map(|param| param.ident.unraw().to_string())
        .collect();
    per_argument::check(&options.complete, &arguments, UNKNOWN_COMPLETED)?;
    per_argument::check(&options.argument_titles, &arguments, UNKNOWN_TITLED)?;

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
    let bind = bind_injected(&params, &krate, &ctx);
    let call = call(&function.sig, &params, &krate, &ctx);
    let builder = builder(&options, description.as_deref(), &params);

    Ok(quote! {
        #function

        #[allow(non_camel_case_types)]
        #[doc(hidden)]
        #vis struct #ident {}

        impl #krate::prompts::PromptDef for #ident {
            fn prompt() -> #krate::prompts::Prompt {
                #krate::prompts::Prompt::new(#name, |#ctx: #krate::Context, __args: #krate::prompts::Arguments| async move {
                    #bind
                    #call
                })
                #builder
            }
        }
    })
}

/// The arguments of `#[prompt(..)]`.
#[derive(Default)]
struct Options {
    name: Option<syn::LitStr>,
    version: Option<syn::LitStr>,
    description: Option<syn::LitStr>,
    title: Option<syn::LitStr>,
    tags: Option<Vec<syn::LitStr>>,
    icons: Option<syn::Expr>,
    auth: Option<syn::Expr>,
    complete: Vec<Entry<syn::Expr>>,
    argument_titles: Vec<Entry<syn::LitStr>>,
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
        } else if key.is_ident("icons") {
            set(&mut self.icons, meta.value()?.parse()?, meta)
        } else if key.is_ident("auth") {
            set(&mut self.auth, meta.value()?.parse()?, meta)
        } else if key.is_ident("complete") {
            set_once(&mut self.complete, per_argument::parse(meta)?, meta)
        } else if key.is_ident("argument_titles") {
            set_once(&mut self.argument_titles, per_argument::parse(meta)?, meta)
        } else if key.is_ident("crate") {
            set(&mut self.krate, meta.value()?.parse()?, meta)
        } else {
            Err(meta.error(UNKNOWN_ARGUMENT))
        }
    }
}

fn set<T>(slot: &mut Option<T>, value: T, meta: &ParseNestedMeta<'_>) -> syn::Result<()> {
    if slot.replace(value).is_some() {
        return Err(meta.error(DUPLICATE_ARGUMENT));
    }
    Ok(())
}

/// Sets a list that may be given once; an empty list counts as unset.
fn set_once<T>(slot: &mut Vec<T>, value: Vec<T>, meta: &ParseNestedMeta<'_>) -> syn::Result<()> {
    if !std::mem::replace(slot, value).is_empty() {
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

/// Binds the injected parameters.  `params::inject` reports a missing
/// `State` as a tool error, which a prompt cannot return, so its bindings
/// run in a closure whose result `__injected` converts.
fn bind_injected(params: &[Param], krate: &syn::Path, ctx: &syn::Ident) -> TokenStream {
    let inject = params::inject(params, krate, ctx);
    if inject.is_empty() {
        return inject;
    }
    let states: Vec<&syn::Ident> = params
        .iter()
        .filter(|param| param.kind == ParamKind::State)
        .map(|param| &param.ident)
        .collect();
    quote! {
        let (#(#states,)*) = #krate::prompts::__injected((|| {
            #inject
            ::core::result::Result::<_, #krate::tools::ToolError>::Ok((#(#states,)*))
        })())?;
    }
}

/// The expression that calls the user's function, as a `Result` with
/// `PromptError` so that reading the arguments with `?` has an error type
/// to convert into.
fn call(
    sig: &syn::Signature,
    params: &[Param],
    krate: &syn::Path,
    ctx: &syn::Ident,
) -> TokenStream {
    let ident = &sig.ident;
    let args = params::call_args(
        params,
        |param| {
            let name = param.ident.unraw().to_string();
            let ty = &param.ty;
            quote!(__args.get::<#ty>(#name)?)
        },
        ctx,
    );
    let await_ = sig.asyncness.map(|_| quote!(.await));
    quote!(::core::result::Result::<_, #krate::prompts::PromptError>::Ok(#ident(#args) #await_))
}

/// The builder calls after `Prompt::new`.
fn builder(options: &Options, description: Option<&str>, params: &[Param]) -> TokenStream {
    let description = description.map(|text| quote!(.description(#text)));
    let arguments = params
        .iter()
        .filter(|param| param.kind == ParamKind::Argument)
        .map(argument);
    let state = params::state_requirements(params);
    let version = options
        .version
        .as_ref()
        .map(|version| quote!(.version(#version)));
    let title = options.title.as_ref().map(|title| quote!(.title(#title)));
    let tags = options
        .tags
        .as_ref()
        .map(|tags| quote!(.tags([#(#tags),*])));
    let icons = options.icons.as_ref().map(|icons| quote!(.icons(#icons)));
    let auth = options.auth.as_ref().map(|auth| quote!(.auth(#auth)));
    let complete = per_argument::calls("complete", &options.complete);
    let titles = per_argument::calls("argument_title", &options.argument_titles);
    quote!(#description #(#arguments)* #state #version #title #tags #icons #auth #complete #titles)
}

/// The `.argument::<T>(name, description)` call that declares a parameter.
fn argument(param: &Param) -> TokenStream {
    let name = param.ident.unraw().to_string();
    let ty = &param.ty;
    let description = params::join_docs(&param.docs).map_or_else(
        || quote!(::core::option::Option::None),
        |text| quote!(::core::option::Option::Some(#text)),
    );
    quote!(.argument::<#ty>(#name, #description))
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

    #[test]
    fn icons_and_auth_become_builder_calls() {
        let expansion = expanded(
            quote!(icons = [icon()], auth = require_scopes(["read"])),
            quote!(
                fn greet() {}
            ),
        );

        assert!(
            expansion
                .contains(&quote!(.icons([icon()]).auth(require_scopes(["read"]))).to_string())
        );
    }

    #[test]
    fn completers_and_argument_titles_become_builder_calls() {
        let expansion = expanded(
            quote!(
                complete(r#type = types, city = |_, _| async { cities() }),
                argument_titles(city = "City")
            ),
            quote!(
                fn trip(city: String, r#type: String) {}
            ),
        );

        assert!(
            expansion.contains(
                &quote!(
                    .complete("type", types)
                    .complete("city", |_, _| async { cities() })
                    .argument_title("city", "City")
                )
                .to_string()
            )
        );
    }

    macro_rules! rejects_names {
        ($($case:ident: ($($attr:tt)*), $message:literal;)*) => {$(
            #[test]
            fn $case() {
                assert_eq!(
                    error(
                        quote!($($attr)*),
                        quote!(
                            fn trip(ctx: &Context, city: String) {}
                        )
                    ),
                    $message
                );
            }
        )*};
    }

    rejects_names! {
        completes_an_unknown_argument: (complete(town = towns)), "complete names an argument that the prompt does not have";
        completes_the_context: (complete(ctx = towns)), "complete names an argument that the prompt does not have";
        titles_an_unknown_argument: (argument_titles(town = "Town")), "argument_titles names an argument that the prompt does not have";
        completes_an_argument_twice: (complete(city = a, city = b)), "this name is given more than once";
        completes_twice: (complete(city = a), complete(city = b)), "this #[prompt] argument is given more than once";
        titles_with_an_expression: (argument_titles(city = title())), "expected string literal";
        completes_a_path: (complete(a::city = a)), "expected this path to be an identifier";
    }

    #[test]
    fn a_sync_function_expands_to_a_prompt_def() {
        assert_eq!(
            expanded(
                quote!(),
                quote! {
                    /// Ask for a code review.
                    fn review_code(
                        /// The code to review.
                        code: String,
                        language: Option<String>,
                    ) -> Vec<Message> {
                        todo!()
                    }
                }
            ),
            quote! {
                /// Ask for a code review.
                fn review_code(code: String, language: Option<String>,) -> Vec<Message> {
                    todo!()
                }

                #[allow(non_camel_case_types)]
                #[doc(hidden)]
                struct review_code {}

                impl ::fastmcp::prompts::PromptDef for review_code {
                    fn prompt() -> ::fastmcp::prompts::Prompt {
                        ::fastmcp::prompts::Prompt::new("review_code", |__ctx: ::fastmcp::Context, __args: ::fastmcp::prompts::Arguments| async move {
                            ::core::result::Result::<_, ::fastmcp::prompts::PromptError>::Ok(
                                review_code(
                                    __args.get::<String>("code")?,
                                    __args.get::<Option<String> >("language")?
                                )
                            )
                        })
                        .description("Ask for a code review.")
                        .argument::<String>("code", ::core::option::Option::Some("The code to review."))
                        .argument::<Option<String> >("language", ::core::option::Option::None)
                    }
                }
            }
            .to_string()
        );
    }

    #[test]
    fn an_async_function_with_injected_parameters_binds_them_first() {
        assert_eq!(
            expanded(
                quote!(version = "1", title = "Review", tags = ["code", "review"]),
                quote! {
                    pub async fn review(ctx: &Context, State(_db): State<Db>, r#type: String) -> String {
                        todo!()
                    }
                }
            ),
            quote! {
                pub async fn review(ctx: &Context, State(_db): State<Db>, r#type: String) -> String {
                    todo!()
                }

                #[allow(non_camel_case_types)]
                #[doc(hidden)]
                pub struct review {}

                impl ::fastmcp::prompts::PromptDef for review {
                    fn prompt() -> ::fastmcp::prompts::Prompt {
                        ::fastmcp::prompts::Prompt::new("review", |__ctx: ::fastmcp::Context, __args: ::fastmcp::prompts::Arguments| async move {
                            let (__param1,) = ::fastmcp::prompts::__injected((|| {
                                fn __assert_injected<T: ::fastmcp::Injected>() {}
                                __assert_injected::<&Context>();
                                __assert_injected::<State<Db> >();
                                let __param1: State<Db> = ::fastmcp::__private::state(&__ctx)?;
                                ::core::result::Result::<_, ::fastmcp::tools::ToolError>::Ok((__param1,))
                            })())?;
                            ::core::result::Result::<_, ::fastmcp::prompts::PromptError>::Ok(
                                review(&__ctx, __param1, __args.get::<String>("type")?).await
                            )
                        })
                        .argument::<String>("type", ::core::option::Option::None)
                        .requires_state::<Db>()
                        .version("1").title("Review")
                        .tags(["code", "review"])
                    }
                }
            }
            .to_string()
        );
    }

    #[test]
    fn name_description_and_crate_override_the_defaults() {
        let expansion = expanded(
            quote!(name = "greet", description = "Say hello.", crate = "my::fm"),
            quote! {
                /// Ignored.
                fn hello() -> String {
                    todo!()
                }
            },
        );

        assert_eq!(
            (
                expansion.contains(":: fastmcp"),
                expansion.contains("Prompt :: new (\"greet\""),
                expansion.contains(". description (\"Say hello.\")"),
                expansion.contains("impl my :: fm :: prompts :: PromptDef for hello"),
            ),
            (false, true, true, true)
        );
    }

    #[test]
    fn a_prompt_without_docs_has_no_description() {
        assert!(
            !expanded(
                quote!(),
                quote!(
                    fn hello() {}
                )
            )
            .contains(". description")
        );
    }

    #[test]
    fn an_unknown_argument_is_rejected() {
        assert!(
            error(
                quote!(blocking),
                quote!(
                    fn hello() {}
                )
            )
            .starts_with("unknown #[prompt] argument")
        );
    }

    #[test]
    fn a_repeated_argument_is_rejected() {
        assert_eq!(
            error(
                quote!(title = "a", title = "b"),
                quote!(
                    fn hello() {}
                )
            ),
            "this #[prompt] argument is given more than once"
        );
    }

    #[test]
    fn tags_must_be_a_list_of_strings() {
        assert_eq!(
            error(
                quote!(tags = [1]),
                quote!(
                    fn hello() {}
                )
            ),
            "expected string literal"
        );
    }

    #[test]
    fn the_crate_override_must_be_a_path() {
        assert_eq!(
            error(
                quote!(crate = "not a path"),
                quote!(
                    fn hello() {}
                )
            ),
            "unexpected token"
        );
    }

    #[test]
    fn only_a_function_can_be_a_prompt() {
        assert_eq!(
            error(
                quote!(),
                quote!(
                    struct Hello;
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
                    fn hello<T>(a: T) {}
                )
            )
            .starts_with("a generic function")
        );
    }

    #[test]
    fn serde_on_a_parameter_is_rejected() {
        assert!(
            error(
                quote!(),
                quote!(
                    fn hello(#[serde(rename = "Language")] lang: String) {}
                )
            )
            .starts_with("#[serde] and #[schemars] apply only to tool arguments")
        );
    }
}
