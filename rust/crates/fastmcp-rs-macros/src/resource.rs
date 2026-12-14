//! Expansion for the `#[resource]` attribute.
//!
//! Like `#[tool]`, the function is kept as written, minus its parameter
//! attributes, and a braced struct of the same name implements
//! `ResourceDef`.  The URI template is parsed here, so a bad template or a
//! mismatch between its variables and the function's parameters is a
//! compile error, and the expansion passes the parsed template on.

use proc_macro2::{Span, TokenStream};
use quote::quote;
use syn::ext::IdentExt;
use syn::meta::ParseNestedMeta;
use syn::parse::{ParseStream, Parser};

use crate::crate_path;
use crate::params::{self, Param, ParamKind};
use crate::per_argument::{self, Entry};
use crate::uri_template::{self, Part};

const UNKNOWN_ARGUMENT: &str = "unknown #[resource] argument; expected name, version, description, \
     title, mime_type, tags, allow_traversal, icons, auth, complete, or crate";
const UNKNOWN_COMPLETED: &str = "complete names a variable that the URI template does not have";
const DUPLICATE_ARGUMENT: &str = "this #[resource] argument is given more than once";

/// Expands `#[resource]`.
pub(crate) fn expand(attr: TokenStream, item: TokenStream) -> syn::Result<TokenStream> {
    let mut options = Options::default();
    let uri = (|input: ParseStream<'_>| options.parse(input)).parse2(attr)?;
    let mut function: syn::ItemFn = syn::parse2(item)?;
    let krate = crate_path::resolve(options.krate.as_ref())?;
    let template = uri_template::parse(&uri.value())
        .map_err(|reason| syn::Error::new(uri.span(), format!("invalid URI template: {reason}")))?;
    let params = params::parse_params(&mut function.sig)?;
    params::reject_field_attributes(&params)?;
    let variables = variables(template.as_deref());
    let bindings = bindings(&params, &variables, &uri)?;
    check_exempt(options.allow_traversal.as_deref(), &variables)?;
    per_argument::check(&options.complete, &variables, UNKNOWN_COMPLETED)?;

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
    let parts = parts(template.as_deref(), &krate);
    let inject = params::inject(&params, &krate, &ctx);
    let call = call(&function.sig, &params, &bindings, &krate, &ctx);
    let builder = builder(&options, &name, description.as_deref(), &params);

    Ok(quote! {
        #function

        #[allow(non_camel_case_types)]
        #[doc(hidden)]
        #vis struct #ident {}

        impl #krate::resources::ResourceDef for #ident {
            fn resource() -> #krate::resources::Resource {
                #krate::resources::Resource::__parsed(#uri, #parts, |#ctx: #krate::Context, __params: #krate::resources::Params| async move {
                    #inject
                    #call
                })
                #builder
            }
        }
    })
}

/// The arguments of `#[resource(..)]` after the URI.
#[derive(Default)]
struct Options {
    name: Option<syn::LitStr>,
    version: Option<syn::LitStr>,
    description: Option<syn::LitStr>,
    title: Option<syn::LitStr>,
    mime_type: Option<syn::LitStr>,
    tags: Option<Vec<syn::LitStr>>,
    allow_traversal: Option<Vec<syn::LitStr>>,
    icons: Option<syn::Expr>,
    auth: Option<syn::Expr>,
    complete: Vec<Entry<syn::Expr>>,
    krate: Option<syn::LitStr>,
}

impl Options {
    /// Parses `"uri", key = value, ..`, returning the URI.
    fn parse(&mut self, input: ParseStream<'_>) -> syn::Result<syn::LitStr> {
        let uri: syn::LitStr = input.parse()?;
        if !input.is_empty() {
            input.parse::<syn::Token![,]>()?;
            let rest: TokenStream = input.parse()?;
            syn::meta::parser(|meta| self.argument(&meta)).parse2(rest)?;
        }
        Ok(uri)
    }

    fn argument(&mut self, meta: &ParseNestedMeta<'_>) -> syn::Result<()> {
        let key = &meta.path;
        if key.is_ident("name") {
            set(&mut self.name, meta.value()?.parse()?, meta)
        } else if key.is_ident("description") {
            set(&mut self.description, meta.value()?.parse()?, meta)
        } else if key.is_ident("title") {
            set(&mut self.title, meta.value()?.parse()?, meta)
        } else if key.is_ident("mime_type") {
            set(&mut self.mime_type, meta.value()?.parse()?, meta)
        } else if key.is_ident("version") {
            set(&mut self.version, meta.value()?.parse()?, meta)
        } else if key.is_ident("tags") {
            set(&mut self.tags, strings(meta)?, meta)
        } else if key.is_ident("allow_traversal") {
            set(&mut self.allow_traversal, strings(meta)?, meta)
        } else if key.is_ident("icons") {
            set(&mut self.icons, meta.value()?.parse()?, meta)
        } else if key.is_ident("auth") {
            set(&mut self.auth, meta.value()?.parse()?, meta)
        } else if key.is_ident("complete") {
            set_once(&mut self.complete, per_argument::parse(meta)?, meta)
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

/// Parses `key = ["a", "b"]`.
fn strings(meta: &ParseNestedMeta<'_>) -> syn::Result<Vec<syn::LitStr>> {
    let content;
    let value = meta.value()?;
    syn::bracketed!(content in value);
    let items =
        content.parse_terminated(<syn::LitStr as syn::parse::Parse>::parse, syn::Token![,])?;
    Ok(items.into_iter().collect())
}

/// The template's variable names, in order.
fn variables(parts: Option<&[Part]>) -> Vec<String> {
    let names = uri_template::variables(parts.unwrap_or_default());
    names.into_iter().map(str::to_owned).collect()
}

/// The Rust name of the parameter that receives the variable `name`: a
/// hyphen, which a Rust name cannot have, becomes an underscore.
fn rust_name(name: &str) -> String {
    name.replace('-', "_")
}

/// Pairs each argument parameter's name with the template variable it
/// receives.  Every argument must name a variable, and every variable must
/// have an argument.
fn bindings(
    params: &[Param],
    variables: &[String],
    uri: &syn::LitStr,
) -> syn::Result<Vec<(String, String)>> {
    check_variable_names(variables, uri)?;
    let arguments: Vec<&Param> = params
        .iter()
        .filter(|param| param.kind == ParamKind::Argument)
        .collect();
    let unbound = variables.iter().find(|variable| {
        let name = rust_name(variable);
        !arguments.iter().any(|param| param.ident.unraw() == name)
    });
    if let Some(variable) = unbound {
        let message = format!(
            "the URI template variable `{variable}` needs a parameter named `{}`",
            rust_name(variable)
        );
        return Err(syn::Error::new(uri.span(), message));
    }
    arguments
        .into_iter()
        .map(|param| {
            let name = param.ident.unraw().to_string();
            let Some(variable) = variables.iter().find(|v| rust_name(v) == name) else {
                let message = format!("`{name}` is not a variable of the URI {:?}", uri.value());
                return Err(syn::Error::new(param.ident.span(), message));
            };
            Ok((name, variable.clone()))
        })
        .collect()
}

/// Checks that each variable can be a Rust parameter name of its own: it
/// does not start with a digit, and no two variables differ only by `-` and
/// `_`, which would both need the same parameter.
fn check_variable_names(variables: &[String], uri: &syn::LitStr) -> syn::Result<()> {
    if let Some(variable) = variables
        .iter()
        .find(|v| v.starts_with(|c: char| c.is_ascii_digit()))
    {
        let message = format!(
            "the URI template variable `{variable}` starts with a digit, so no parameter can \
             have its name; rename the variable"
        );
        return Err(syn::Error::new(uri.span(), message));
    }
    let mut names: Vec<(String, &String)> = variables.iter().map(|v| (rust_name(v), v)).collect();
    names.sort();
    match names.windows(2).find(|pair| pair[0].0 == pair[1].0) {
        Some(pair) => {
            let message = format!(
                "the URI template variables `{}` and `{}` would both need the parameter `{}`; \
                 rename one of them",
                pair[0].1, pair[1].1, pair[0].0
            );
            Err(syn::Error::new(uri.span(), message))
        }
        None => Ok(()),
    }
}

/// Checks that every `allow_traversal` name is a template variable.
fn check_exempt(exempt: Option<&[syn::LitStr]>, variables: &[String]) -> syn::Result<()> {
    let unknown = (exempt.unwrap_or_default().iter())
        .find(|name| !variables.iter().any(|v| *v == name.value()));
    match unknown {
        Some(name) => Err(syn::Error::new(
            name.span(),
            "allow_traversal names a variable that the URI template does not have",
        )),
        None => Ok(()),
    }
}

/// The parsed template as an `Option<Vec<Part>>` expression.
fn parts(template: Option<&[Part]>, krate: &syn::Path) -> TokenStream {
    let Some(parts) = template else {
        return quote!(::core::option::Option::None);
    };
    let parts = parts.iter().map(|part| match part {
        Part::Literal(text) => {
            quote!(#krate::resources::Part::Literal(::std::string::String::from(#text)))
        }
        Part::Variable { name, path } => quote!(#krate::resources::Part::Variable {
            name: ::std::string::String::from(#name),
            path: #path,
        }),
    });
    quote!(::core::option::Option::Some(::std::vec![#(#parts),*]))
}

/// The expression that calls the user's function, as a `Result` with
/// `ParamError` so that the `?` of the injected bindings and of each parsed
/// argument has an error type to convert into.  Arguments are parsed in the
/// call itself rather than bound to names first, so that no binding can
/// shadow the function.
fn call(
    sig: &syn::Signature,
    params: &[Param],
    bindings: &[(String, String)],
    krate: &syn::Path,
    ctx: &syn::Ident,
) -> TokenStream {
    let ident = &sig.ident;
    let args = params::call_args(
        params,
        |param| {
            let name = param.ident.unraw().to_string();
            let found = bindings.iter().find(|(bound, _)| *bound == name);
            let variable = found.map_or("", |(_, variable)| variable.as_str());
            let ty = &param.ty;
            quote!(__params.parse::<#ty>(#variable)?)
        },
        ctx,
    );
    let call = if sig.asyncness.is_some() {
        quote!(#ident(#args).await)
    } else {
        quote!(#ident(#args))
    };
    quote!(::core::result::Result::<_, #krate::resources::ParamError>::Ok(#call))
}

/// The builder calls after `Resource::__parsed`.
fn builder(
    options: &Options,
    name: &str,
    description: Option<&str>,
    params: &[Param],
) -> TokenStream {
    let description = description.map(|text| quote!(.description(#text)));
    let state = params::state_requirements(params);
    let version = options
        .version
        .as_ref()
        .map(|version| quote!(.version(#version)));
    let title = options.title.as_ref().map(|title| quote!(.title(#title)));
    let mime_type = (options.mime_type.as_ref()).map(|mime| quote!(.mime_type(#mime)));
    let tags = options
        .tags
        .as_ref()
        .map(|tags| quote!(.tags([#(#tags),*])));
    let allow =
        (options.allow_traversal.as_ref()).map(|names| quote!(.allow_traversal([#(#names),*])));
    let icons = options.icons.as_ref().map(|icons| quote!(.icons(#icons)));
    let auth = options.auth.as_ref().map(|auth| quote!(.auth(#auth)));
    let complete = per_argument::calls("complete", &options.complete);
    quote!(.name(#name) #description #state #version #title #mime_type #tags #allow #icons #auth #complete)
}

#[cfg(test)]
mod tests {
    use super::{Part, expand, uri_template};
    use proc_macro2::TokenStream;
    use quote::quote;

    fn expanded(attr: TokenStream, item: TokenStream) -> String {
        expand(attr, item).unwrap().to_string()
    }

    fn error(attr: TokenStream, item: TokenStream) -> String {
        expand(attr, item).err().unwrap().to_string()
    }

    #[test]
    fn a_fixed_uri_expands_to_a_resource_def() {
        assert_eq!(
            expanded(
                quote!("config://app", mime_type = "application/json"),
                quote! {
                    /// The service configuration.
                    fn config() -> Json<Value> {
                        todo!()
                    }
                }
            ),
            quote! {
                /// The service configuration.
                fn config() -> Json<Value> {
                    todo!()
                }

                #[allow(non_camel_case_types)]
                #[doc(hidden)]
                struct config {}

                impl ::fastmcp::resources::ResourceDef for config {
                    fn resource() -> ::fastmcp::resources::Resource {
                        ::fastmcp::resources::Resource::__parsed("config://app", ::core::option::Option::None, |__ctx: ::fastmcp::Context, __params: ::fastmcp::resources::Params| async move {
                            ::core::result::Result::<_, ::fastmcp::resources::ParamError>::Ok(config())
                        })
                        .name("config")
                        .description("The service configuration.")
                        .mime_type("application/json")
                    }
                }
            }
            .to_string()
        );
    }

    #[test]
    fn icons_and_auth_become_builder_calls() {
        let expansion = expanded(
            quote!(
                "config://app",
                auth = require_scopes(["read"]),
                icons = [icon()]
            ),
            quote!(
                fn config() {}
            ),
        );

        assert!(expansion.contains(
            &quote!(.name("config").icons([icon()]).auth(require_scopes(["read"]))).to_string()
        ));
    }

    #[test]
    fn completers_become_builder_calls() {
        let expansion = expanded(
            quote!(
                "weather://{city}/{day}",
                complete(city = cities, day = days)
            ),
            quote!(
                fn weather(city: String, day: String) {}
            ),
        );

        assert!(
            expansion
                .contains(&quote!(.complete("city", cities).complete("day", days)).to_string())
        );
    }

    #[test]
    fn a_template_with_injected_parameters_expands_to_a_resource_def() {
        assert_eq!(
            expanded(
                quote!("users://{id}/{git-ref*}", version = "1", title = "Profile", tags = ["users"], allow_traversal = ["git-ref"]),
                quote! {
                    pub async fn profile(ctx: &Context, State(db): State<Db>, id: u32, git_ref: String) -> String {
                        todo!()
                    }
                }
            ),
            quote! {
                pub async fn profile(ctx: &Context, State(db): State<Db>, id: u32, git_ref: String) -> String {
                    todo!()
                }

                #[allow(non_camel_case_types)]
                #[doc(hidden)]
                pub struct profile {}

                impl ::fastmcp::resources::ResourceDef for profile {
                    fn resource() -> ::fastmcp::resources::Resource {
                        ::fastmcp::resources::Resource::__parsed(
                            "users://{id}/{git-ref*}",
                            ::core::option::Option::Some(::std::vec![
                                ::fastmcp::resources::Part::Literal(::std::string::String::from("users://")),
                                ::fastmcp::resources::Part::Variable { name: ::std::string::String::from("id"), path: false, },
                                ::fastmcp::resources::Part::Literal(::std::string::String::from("/")),
                                ::fastmcp::resources::Part::Variable { name: ::std::string::String::from("git-ref"), path: true, }
                            ]),
                            |__ctx: ::fastmcp::Context, __params: ::fastmcp::resources::Params| async move {
                                fn __assert_injected<T: ::fastmcp::Injected>() {}
                                __assert_injected::<&Context>();
                                __assert_injected::<State<Db> >();
                                let __param1: State<Db> = ::fastmcp::__private::state(&__ctx)?;
                                ::core::result::Result::<_, ::fastmcp::resources::ParamError>::Ok(
                                    profile(
                                        &__ctx,
                                        __param1,
                                        __params.parse::<u32>("id")?,
                                        __params.parse::<String>("git-ref")?
                                    ).await
                                )
                            }
                        )
                        .name("profile")
                        .requires_state::<Db>()
                        .version("1").title("Profile")
                        .tags(["users"])
                        .allow_traversal(["git-ref"])
                    }
                }
            }
            .to_string()
        );
    }

    #[test]
    fn name_and_description_override_the_function() {
        let expansion = expanded(
            quote!(
                "config://app",
                name = "settings",
                description = "Settings.",
                crate = "my::fm"
            ),
            quote!(
                /// The configuration.
                fn r#config() {}
            ),
        );

        assert_eq!(
            (
                expansion.contains(". name (\"settings\") . description (\"Settings.\")"),
                expansion.contains("impl my :: fm :: resources :: ResourceDef for r#config"),
            ),
            (true, true)
        );
    }

    #[test]
    fn a_raw_identifier_names_the_resource_without_its_prefix() {
        assert!(
            expanded(
                quote!("items://{type}"),
                quote!(
                    fn r#match(r#type: String) {}
                )
            )
            .contains(". name (\"match\")")
        );
    }

    #[test]
    fn a_template_over_the_length_limit_is_rejected() {
        let uri = syn::LitStr::new(
            &format!("a://{{x}}/{}", "a".repeat(8192)),
            proc_macro2::Span::call_site(),
        );

        assert_eq!(
            error(
                quote!(#uri),
                quote!(
                    fn f(x: String) {}
                )
            ),
            "invalid URI template: a template must be at most 8192 bytes long"
        );
    }

    #[test]
    fn templates_parse_into_parts() {
        assert_eq!(
            uri_template::parse("a{b}c{d*}"),
            Ok(Some(vec![
                Part::Literal("a".to_owned()),
                Part::Variable {
                    name: "b".to_owned(),
                    path: false
                },
                Part::Literal("c".to_owned()),
                Part::Variable {
                    name: "d".to_owned(),
                    path: true
                },
            ]))
        );
    }

    /// One test per case: the attribute arguments, the item, and the error.
    macro_rules! rejects {
        ($($case:ident: ($($attr:tt)*), ($($item:tt)*), $message:expr;)*) => {$(
            #[test]
            fn $case() {
                assert_eq!(error(quote!($($attr)*), quote!($($item)*)), $message);
            }
        )*};
    }

    rejects! {
        missing_uri: (), (fn f() {}), "unexpected end of input, expected string literal";
        uri_not_a_string: (config), (fn f() {}), "expected string literal";
        no_comma: ("a://b" name = "x"), (fn f() {}), "expected `,`";
        unknown_argument: ("a://b", hidden), (fn f() {}), "unknown #[resource] argument; expected name, version, description, title, mime_type, tags, allow_traversal, icons, auth, complete, or crate";
        repeated_argument: ("a://b", title = "x", title = "y"), (fn f() {}), "this #[resource] argument is given more than once";
        completes_an_unknown_variable: ("a://{x}", complete(y = ys)), (fn f(x: String) {}), "complete names a variable that the URI template does not have";
        completes_a_fixed_uri: ("a://b", complete(x = xs)), (fn f() {}), "complete names a variable that the URI template does not have";
        completes_twice: ("a://{x}", complete(x = a), complete(x = b)), (fn f(x: String) {}), "this #[resource] argument is given more than once";
        not_a_function: ("a://b"), (struct S;), "expected `fn`";
        bad_crate: ("a://b", crate = "a b"), (fn f() {}), "unexpected token";
        query: ("items://{id}{?limit}"), (fn f(id: u32) {}), "invalid URI template: a variable must be {name} or {name*}, with a name of letters, digits, `_`, and `-`; query expressions such as {?a,b} are not supported";
        unclosed: ("items://{id"), (fn f() {}), "invalid URI template: a `{` has no matching `}`";
        unopened: ("items://{id}}"), (fn f(id: u32) {}), "invalid URI template: a `}` has no matching `{`";
        repeated_variable: ("items://{id}/{id}"), (fn f(id: u32) {}), "invalid URI template: a variable appears more than once";
        generic: ("a://b"), (fn f<T>() {}), "a generic function cannot be a tool, resource, or prompt; build it with Tool::new, Resource::new, or Prompt::new instead";
        unbound_variable: ("users://{id}/{git-ref}"), (fn f(id: u32) {}), "the URI template variable `git-ref` needs a parameter named `git_ref`";
        extra_argument: ("users://{id}"), (fn f(id: u32, name: String) {}), "`name` is not a variable of the URI \"users://{id}\"";
        argument_on_fixed_uri: ("config://app"), (fn f(name: String) {}), "`name` is not a variable of the URI \"config://app\"";
        digit_variable: ("items://{1x}"), (fn f() {}), "the URI template variable `1x` starts with a digit, so no parameter can have its name; rename the variable";
        colliding_variables: ("x://{a-b}/{a_b}"), (fn f(a_b: String) {}), "the URI template variables `a-b` and `a_b` would both need the parameter `a_b`; rename one of them";
        serde_on_a_parameter: ("x://{id}"), (fn f(#[serde(rename = "Id")] id: String) {}), "#[serde] and #[schemars] apply only to tool arguments; a resource or prompt argument is read by its parameter name, with no schema of its own";
        reference_parameter: ("x://{id}"), (fn f(id: &str) {}), "an argument must be an owned type, such as String instead of &str or Vec<T> instead of &[T], because it is deserialized from the request; only the context can be borrowed, as `ctx: &Context`";
        unknown_exemption: ("docs://{path*}", allow_traversal = ["ref"]), (fn f(path: String) {}), "allow_traversal names a variable that the URI template does not have";
        exemption_not_a_list: ("docs://{path*}", allow_traversal = "path"), (fn f(path: String) {}), "expected square brackets";
    }
}
