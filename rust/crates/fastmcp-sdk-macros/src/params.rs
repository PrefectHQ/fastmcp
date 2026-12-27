//! Reading a function's parameters for the `#[tool]`, `#[resource]`, and
//! `#[prompt]` attributes: which ones the caller supplies as arguments, and
//! which ones fastmcp injects from the request.

use proc_macro2::{Span, TokenStream};
use quote::{ToTokens, format_ident, quote, quote_spanned};
use syn::spanned::Spanned;

/// Where a parameter's value comes from.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum ParamKind {
    /// A value the caller supplies, described by the input schema.
    Argument,
    /// The request's `Context`, by value or by reference.
    Context { by_ref: bool },
    /// A `State<T>` registered on the server.
    State,
}

/// One parameter of the user's function.
pub(crate) struct Param {
    /// The parameter's name for an `Argument`.  An injected parameter's
    /// pattern may destructure, as in `State(db): State<Db>`, so it gets a
    /// generated name, and the user's function applies the pattern.
    pub(crate) ident: syn::Ident,
    pub(crate) ty: syn::Type,
    /// The parameter's doc comment, one entry per line as written.
    pub(crate) docs: Vec<String>,
    /// The `#[serde(..)]` and `#[schemars(..)]` attributes, to forward onto
    /// the generated field.
    pub(crate) attrs: Vec<syn::Attribute>,
    pub(crate) kind: ParamKind,
}

const UNSUPPORTED_SELF: &str = "a method cannot be a tool, resource, or prompt; \
     build it with Tool::new, Resource::new, or Prompt::new instead";
const UNSUPPORTED_GENERICS: &str = "a generic function cannot be a tool, resource, or prompt; \
     build it with Tool::new, Resource::new, or Prompt::new instead";
const UNNAMED_ARGUMENT: &str =
    "an argument needs a plain name, like `city: String`, because the name is its schema property";
const STATE_WITHOUT_TYPE: &str = "parameters named State are injected by fastmcp and need a \
     type argument, as in `State<Db>`; mark this one #[arg] to make it a tool argument";
const ARG_WITH_ARGUMENTS: &str = "#[arg] takes no arguments";
const ARG_REPEATED: &str = "#[arg] is given more than once";
const UNSUPPORTED_UNSAFE: &str = "an unsafe function cannot be a tool, resource, or prompt; \
     call it from a safe function and mark that one instead";
const CFG_ON_PARAMETER: &str = "#[cfg] and #[cfg_attr] cannot be put on a parameter here, \
     because the generated call would still pass the argument; put the condition on the \
     function, or write two versions of it";
const REFERENCE_ARGUMENT: &str = "an argument must be an owned type, such as String instead \
     of &str or Vec<T> instead of &[T], because it is deserialized from the request; only \
     the context can be borrowed, as `ctx: &Context`";
const IMPL_TRAIT_ARGUMENT: &str =
    "an argument cannot have an `impl Trait` type; name a concrete type, such as String";
const FIELD_ATTRIBUTE: &str = "#[serde] and #[schemars] apply only to tool arguments; \
     a resource or prompt argument is read by its parameter name, with no schema of its own";

/// Reads the signature's parameters and removes doc, `#[arg]`, `#[serde]`,
/// and `#[schemars]` attributes from it, because rustc rejects them on
/// function parameters.  Errors on `self`, generics, and argument patterns
/// that are not a plain name.
pub(crate) fn parse_params(sig: &mut syn::Signature) -> syn::Result<Vec<Param>> {
    if !sig.generics.params.is_empty() || sig.generics.where_clause.is_some() {
        return Err(syn::Error::new(sig.generics.span(), UNSUPPORTED_GENERICS));
    }
    if let syn::Safety::Unsafe(unsafety) = sig.safety {
        return Err(syn::Error::new(unsafety.span, UNSUPPORTED_UNSAFE));
    }
    sig.inputs
        .iter_mut()
        .enumerate()
        .map(|(index, input)| match input {
            syn::FnArg::Receiver(receiver) => {
                Err(syn::Error::new(receiver.span(), UNSUPPORTED_SELF))
            }
            syn::FnArg::Typed(typed) => parse_param(index, typed),
        })
        .collect()
}

fn parse_param(index: usize, typed: &mut syn::PatType) -> syn::Result<Param> {
    let mut forced = false;
    for attr in &typed.attrs {
        let path = attr.path();
        if path.is_ident("cfg") || path.is_ident("cfg_attr") {
            return Err(syn::Error::new(attr.span(), CFG_ON_PARAMETER));
        }
        if !path.is_ident("arg") {
            continue;
        }
        attr.meta
            .require_path_only()
            .map_err(|_| syn::Error::new(attr.span(), ARG_WITH_ARGUMENTS))?;
        if forced {
            return Err(syn::Error::new(attr.span(), ARG_REPEATED));
        }
        forced = true;
    }
    let docs = doc_lines(&typed.attrs);
    let attrs: Vec<syn::Attribute> = typed
        .attrs
        .iter()
        .filter(|attr| attr.path().is_ident("serde") || attr.path().is_ident("schemars"))
        .cloned()
        .collect();
    typed.attrs.retain(|attr| {
        !["doc", "arg", "serde", "schemars"]
            .iter()
            .any(|name| attr.path().is_ident(name))
    });
    let kind = if forced {
        ParamKind::Argument
    } else {
        classify(&typed.ty)
    };
    if kind == ParamKind::Argument {
        check_argument_type(&typed.ty)?;
    }
    let ident = match (kind, &*typed.pat) {
        (ParamKind::Argument, syn::Pat::Ident(pat)) => pat.ident.clone(),
        (ParamKind::Argument, pat) => return Err(syn::Error::new(pat.span(), UNNAMED_ARGUMENT)),
        (ParamKind::State, _) if state_type(&typed.ty).is_none() => {
            return Err(syn::Error::new(typed.ty.span(), STATE_WITHOUT_TYPE));
        }
        _ => format_ident!("__param{}", index, span = Span::mixed_site()),
    };
    Ok(Param {
        ident,
        ty: (*typed.ty).clone(),
        docs,
        attrs,
        kind,
    })
}

/// Rejects argument types that cannot be deserialized into a value the
/// function owns, with a message that says what to write instead.
fn check_argument_type(ty: &syn::Type) -> syn::Result<()> {
    match ty {
        syn::Type::Reference(_) => Err(syn::Error::new(ty.span(), REFERENCE_ARGUMENT)),
        syn::Type::ImplTrait(_) => Err(syn::Error::new(ty.span(), IMPL_TRAIT_ARGUMENT)),
        _ => Ok(()),
    }
}

/// Rejects `#[serde]` and `#[schemars]` on the parameters of a resource or
/// prompt, which have no generated struct for the attributes to apply to.
pub(crate) fn reject_field_attributes(params: &[Param]) -> syn::Result<()> {
    match params.iter().find_map(|param| param.attrs.first()) {
        Some(attr) => Err(syn::Error::new(attr.span(), FIELD_ATTRIBUTE)),
        None => Ok(()),
    }
}

/// Injects a parameter whose type's last path segment is `Context`, `&Context`,
/// or `State`.  The rule reads names, not types, so `#[arg]` overrides it and
/// the `Injected` assertion in `inject` catches a misread.
fn classify(ty: &syn::Type) -> ParamKind {
    match ty {
        syn::Type::Reference(reference)
            if reference.mutability.is_none() && is_named(&reference.elem, "Context") =>
        {
            ParamKind::Context { by_ref: true }
        }
        _ if is_named(ty, "Context") => ParamKind::Context { by_ref: false },
        _ if is_named(ty, "State") => ParamKind::State,
        _ => ParamKind::Argument,
    }
}

fn is_named(ty: &syn::Type, name: &str) -> bool {
    last_segment(ty).is_some_and(|segment| segment.ident == name)
}

fn last_segment(ty: &syn::Type) -> Option<&syn::PathSegment> {
    match ty {
        syn::Type::Path(path) => path.path.segments.last(),
        _ => None,
    }
}

/// The `T` in `State<T>`.
fn state_type(ty: &syn::Type) -> Option<&syn::Type> {
    let syn::PathArguments::AngleBracketed(arguments) = &last_segment(ty)?.arguments else {
        return None;
    };
    match arguments.args.first() {
        Some(syn::GenericArgument::Type(inner)) if arguments.args.len() == 1 => Some(inner),
        _ => None,
    }
}

/// The `#[doc = ".."]` string values, in order.  A doc attribute whose value
/// is not a string literal, such as `include_str!(..)`, is skipped.
fn doc_lines(attrs: &[syn::Attribute]) -> Vec<String> {
    attrs
        .iter()
        .filter(|attr| attr.path().is_ident("doc"))
        .filter_map(|attr| match &attr.meta {
            syn::Meta::NameValue(syn::MetaNameValue {
                value:
                    syn::Expr::Lit(syn::ExprLit {
                        lit: syn::Lit::Str(text),
                        ..
                    }),
                ..
            }) => Some(text.value()),
            _ => None,
        })
        .collect()
}

/// Joins doc comment lines into one description: the single space after
/// `///` is dropped, deeper indentation is kept for Markdown, and blank
/// lines at either end are trimmed.  `None` when nothing is left.
pub(crate) fn join_docs(lines: &[String]) -> Option<String> {
    let text = lines
        .iter()
        .map(|line| line.strip_prefix(' ').unwrap_or(line).trim_end())
        .collect::<Vec<_>>()
        .join("\n");
    let text = text.trim_matches('\n');
    (!text.is_empty()).then(|| text.to_owned())
}

/// The item's doc comment as one string.
pub(crate) fn doc_comment(attrs: &[syn::Attribute]) -> Option<String> {
    join_docs(&doc_lines(attrs))
}

/// `let` bindings for injected `State` parameters, reading from `ctx`, plus
/// an `Injected` assertion per injected parameter.  The bindings use `?`, so
/// the enclosing block's error type needs `From<ToolError>`.
pub(crate) fn inject(params: &[Param], krate: &syn::Path, ctx: &syn::Ident) -> TokenStream {
    let injected: Vec<&Param> = params
        .iter()
        .filter(|param| param.kind != ParamKind::Argument)
        .collect();
    if injected.is_empty() {
        return TokenStream::new();
    }
    let assertions = injected.iter().map(|param| {
        let ty = &param.ty;
        quote_spanned!(ty.span()=> __assert_injected::<#ty>();)
    });
    let bindings = injected
        .iter()
        .filter(|param| param.kind == ParamKind::State)
        .map(|param| {
            let ident = &param.ident;
            let ty = &param.ty;
            quote!(let #ident: #ty = #krate::__private::state(&#ctx)?;)
        });
    quote! {
        fn __assert_injected<T: #krate::Injected>() {}
        #(#assertions)*
        #(#bindings)*
    }
}

/// The argument list for calling the user's function, given an expression
/// per `Argument`.
pub(crate) fn call_args(
    params: &[Param],
    argument: impl Fn(&Param) -> TokenStream,
    ctx: &syn::Ident,
) -> TokenStream {
    let args = params.iter().map(|param| match param.kind {
        ParamKind::Argument => argument(param),
        ParamKind::Context { by_ref: false } => quote!(#ctx.clone()),
        ParamKind::Context { by_ref: true } => quote!(&#ctx),
        ParamKind::State => param.ident.to_token_stream(),
    });
    quote!(#(#args),*)
}

/// `.requires_state::<T>()` calls, one per `State` parameter.
pub(crate) fn state_requirements(params: &[Param]) -> TokenStream {
    let calls = params
        .iter()
        .filter(|param| param.kind == ParamKind::State)
        .filter_map(|param| state_type(&param.ty))
        .map(|ty| quote!(.requires_state::<#ty>()));
    quote!(#(#calls)*)
}

#[cfg(test)]
mod tests {
    use super::{
        Param, ParamKind, call_args, doc_comment, inject, parse_params, reject_field_attributes,
        state_requirements,
    };
    use proc_macro2::TokenStream;
    use quote::{ToTokens, quote};

    fn parse(mut signature: TokenStream) -> (syn::Signature, syn::Result<Vec<Param>>) {
        signature.extend(quote!({}));
        let mut function: syn::ItemFn = syn::parse2(signature).unwrap();
        let params = parse_params(&mut function.sig);
        (function.sig, params)
    }

    fn params(signature: TokenStream) -> Vec<Param> {
        parse(signature).1.unwrap()
    }

    fn error(signature: TokenStream) -> String {
        parse(signature).1.err().unwrap().to_string()
    }

    fn kinds(signature: TokenStream) -> Vec<ParamKind> {
        params(signature).iter().map(|param| param.kind).collect()
    }

    fn render(tokens: impl ToTokens) -> String {
        tokens.to_token_stream().to_string()
    }

    fn ctx() -> syn::Ident {
        syn::parse_quote!(__ctx)
    }

    fn krate() -> syn::Path {
        syn::parse_quote!(::fastmcp)
    }

    #[test]
    fn plain_parameters_are_arguments() {
        assert_eq!(
            kinds(quote!(fn f(a: i64, b: Option<String>))),
            [ParamKind::Argument, ParamKind::Argument]
        );
    }

    #[test]
    fn context_and_state_are_injected() {
        assert_eq!(
            kinds(quote!(fn f(ctx: Context, other: &fastmcp::Context, State(db): State<Db>))),
            [
                ParamKind::Context { by_ref: false },
                ParamKind::Context { by_ref: true },
                ParamKind::State,
            ]
        );
    }

    #[test]
    fn a_mutable_context_reference_is_an_argument_and_rejected() {
        assert!(
            error(quote!(fn f(ctx: &mut Context))).starts_with("an argument must be an owned type")
        );
    }

    #[test]
    fn arg_forces_a_parameter_into_the_schema() {
        assert_eq!(
            kinds(quote!(fn f(#[arg] context: Context, #[arg] state: my::State))),
            [ParamKind::Argument, ParamKind::Argument]
        );
    }

    #[test]
    fn an_argument_keeps_its_name() {
        assert_eq!(
            render(&params(quote!(fn f(mut city: String)))[0].ident),
            "city"
        );
    }

    #[test]
    fn an_injected_parameter_gets_a_generated_name() {
        let names: Vec<String> = params(quote!(fn f(a: i64, ctx: Context, State(db): State<Db>)))
            .iter()
            .map(|param| render(&param.ident))
            .collect();

        assert_eq!(names, ["a", "__param1", "__param2"]);
    }

    #[test]
    fn parameter_attributes_are_removed_from_the_signature() {
        let (signature, _) = parse(quote!(fn f(
            /// The city.
            #[serde(default)]
            #[schemars(length(min = 1))]
            #[arg]
            #[allow(unused)]
            city: String
        )));

        assert_eq!(render(signature), "fn f (# [allow (unused)] city : String)");
    }

    #[test]
    fn serde_and_schemars_attributes_are_kept_for_the_field() {
        let param = &params(quote!(fn f(
            #[serde(default)]
            #[schemars(length(min = 1))]
            #[allow(unused)]
            city: String
        )))[0];

        let attrs = &param.attrs;
        assert_eq!(
            render(quote!(#(#attrs)*)),
            "# [serde (default)] # [schemars (length (min = 1))]"
        );
    }

    #[test]
    fn parameter_docs_are_kept_line_by_line() {
        let param = &params(quote!(fn f(
            /// The city.
            /// Any spelling.
            city: String
        )))[0];

        assert_eq!(param.docs, [" The city.", " Any spelling."]);
    }

    #[test]
    fn the_type_is_kept() {
        let param = &params(quote!(fn f(State(db): State<Db>)))[0];

        assert_eq!(render(&param.ty), "State < Db >");
    }

    #[test]
    fn self_is_rejected() {
        assert!(error(quote!(fn f(&self, a: i64))).starts_with("a method cannot be"));
    }

    #[test]
    fn generic_parameters_are_rejected() {
        assert!(error(quote!(fn f<T>(a: T))).starts_with("a generic function cannot be"));
    }

    #[test]
    fn a_where_clause_is_rejected() {
        assert!(
            error(quote!(fn f(a: i64) where i64: Copy)).starts_with("a generic function cannot be")
        );
    }

    #[test]
    fn an_argument_pattern_is_rejected() {
        assert!(
            error(quote!(fn f((a, b): (i64, i64)))).starts_with("an argument needs a plain name")
        );
    }

    #[test]
    fn a_wildcard_argument_is_rejected() {
        assert!(error(quote!(fn f(_: i64))).starts_with("an argument needs a plain name"));
    }

    #[test]
    fn state_without_a_type_argument_is_rejected() {
        assert!(error(quote!(fn f(state: State))).starts_with("parameters named State"));
    }

    #[test]
    fn state_with_two_type_arguments_is_rejected() {
        assert!(error(quote!(fn f(state: State<A, B>))).starts_with("parameters named State"));
    }

    #[test]
    fn state_with_a_lifetime_argument_is_rejected() {
        assert!(error(quote!(fn f(state: State<'static>))).starts_with("parameters named State"));
    }

    /// One test per case: the signature and the start of the error.
    macro_rules! rejects {
        ($($case:ident: ($($signature:tt)*), $message:expr;)*) => {$(
            #[test]
            fn $case() {
                let error = error(quote!($($signature)*));
                assert!(error.starts_with($message), "{error}");
            }
        )*};
    }

    rejects! {
        cfg_on_a_parameter: (fn f(#[cfg(any())] x: i64, y: i64)), "#[cfg] and #[cfg_attr] cannot be put on a parameter";
        cfg_attr_on_a_parameter: (fn f(#[cfg_attr(all(), serde(default))] x: i64)), "#[cfg] and #[cfg_attr] cannot be put on a parameter";
        cfg_on_context: (fn f(#[cfg(any())] ctx: Context)), "#[cfg] and #[cfg_attr] cannot be put on a parameter";
        repeated_arg: (fn f(#[arg] #[arg] x: i64)), "#[arg] is given more than once";
        unsafe_function: (unsafe fn f(x: i64)), "an unsafe function cannot be a tool";
        str_argument: (fn f(s: &str)), "an argument must be an owned type, such as String instead of &str";
        slice_argument: (fn f(s: &'static [u8])), "an argument must be an owned type";
        impl_trait_argument: (fn f(s: impl Into<String>)), "an argument cannot have an `impl Trait` type";
    }

    #[test]
    fn field_attributes_are_rejected_where_they_have_no_field() {
        let error =
            reject_field_attributes(&params(quote!(fn f(a: i64, #[serde(rename = "B")] b: i64))));

        assert!(
            error
                .unwrap_err()
                .to_string()
                .starts_with("#[serde] and #[schemars] apply only to tool arguments")
        );
    }

    #[test]
    fn parameters_without_field_attributes_pass() {
        assert!(reject_field_attributes(&params(quote!(fn f(a: i64, ctx: &Context)))).is_ok());
    }

    #[test]
    fn arg_with_arguments_is_rejected() {
        assert_eq!(
            error(quote!(fn f(#[arg(x)] a: i64))),
            "#[arg] takes no arguments"
        );
    }

    fn documented(mut attrs: TokenStream) -> Option<String> {
        attrs.extend(quote!(
            fn f() {}
        ));
        let function: syn::ItemFn = syn::parse2(attrs).unwrap();
        doc_comment(&function.attrs)
    }

    #[test]
    fn a_doc_comment_joins_its_lines() {
        assert_eq!(
            documented(quote!(
                /// Add two numbers.
                ///
                /// Example:
                ///     add(2, 3)
            )),
            Some("Add two numbers.\n\nExample:\n    add(2, 3)".to_owned())
        );
    }

    #[test]
    fn a_doc_comment_trims_blank_lines_at_the_ends() {
        assert_eq!(
            documented(quote!(
                ///
                /// Add.
                ///
            )),
            Some("Add.".to_owned())
        );
    }

    #[test]
    fn a_doc_attribute_without_a_leading_space_is_kept_whole() {
        assert_eq!(documented(quote!(#[doc = "Add."])), Some("Add.".to_owned()));
    }

    #[test]
    fn a_doc_attribute_that_is_not_a_literal_is_skipped() {
        assert_eq!(
            documented(quote!(#[doc = include_str!("x.md")] #[inline])),
            None
        );
    }

    #[test]
    fn a_blank_doc_comment_is_none() {
        assert_eq!(
            documented(quote!(///
            )),
            None
        );
    }

    #[test]
    fn nothing_is_injected_for_arguments_only() {
        assert!(inject(&params(quote!(fn f(a: i64))), &krate(), &ctx()).is_empty());
    }

    #[test]
    fn injected_parameters_are_asserted_and_state_is_bound() {
        let params = params(quote!(fn f(a: i64, ctx: Context, State(db): State<Db>)));

        assert_eq!(
            render(inject(&params, &krate(), &ctx())),
            render(quote! {
                fn __assert_injected<T: ::fastmcp::Injected>() {}
                __assert_injected::<Context>();
                __assert_injected::<State<Db> >();
                let __param2: State<Db> = ::fastmcp::__private::state(&__ctx)?;
            })
        );
    }

    #[test]
    fn call_args_pass_arguments_context_and_state() {
        let params =
            params(quote!(fn f(a: i64, ctx: Context, borrowed: &Context, State(db): State<Db>)));
        let argument = |param: &Param| {
            let ident = &param.ident;
            quote!(__args.#ident)
        };

        assert_eq!(
            render(call_args(&params, argument, &ctx())),
            render(quote!(__args.a, __ctx.clone(), &__ctx, __param3))
        );
    }

    #[test]
    fn each_state_parameter_is_required() {
        let params =
            params(quote!(fn f(a: i64, x: State<Db>, ctx: Context, y: fastmcp::State<Cache>)));

        assert_eq!(
            render(state_requirements(&params)),
            render(quote!(.requires_state::<Db>().requires_state::<Cache>()))
        );
    }
}
