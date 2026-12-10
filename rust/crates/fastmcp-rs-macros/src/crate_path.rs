//! The path that generated code uses to reach the `fastmcp` library.

use proc_macro_crate::FoundCrate;
use proc_macro2::Span;

/// The path to the `fastmcp` library: the `crate = ".."` override when one
/// is given, otherwise the name the calling package's `Cargo.toml` gives
/// the `fastmcp-rs` dependency.
pub(crate) fn resolve(override_: Option<&syn::LitStr>) -> syn::Result<syn::Path> {
    match override_ {
        Some(path) => path.parse(),
        None => Ok(from_found(proc_macro_crate::crate_name("fastmcp-rs"))),
    }
}

/// Maps what `proc-macro-crate` found to a path.  It reports the dependency
/// key, so the unrenamed `fastmcp_rs` key maps to the library name
/// `fastmcp`, and a lookup that fails assumes the unrenamed library.
fn from_found<E>(found: Result<FoundCrate, E>) -> syn::Path {
    match found {
        Ok(FoundCrate::Name(name)) if name != "fastmcp_rs" => {
            let ident = syn::Ident::new(&name, Span::call_site());
            syn::parse_quote!(::#ident)
        }
        _ => syn::parse_quote!(::fastmcp),
    }
}

/// The path as a string, for attributes such as `#[serde(crate = "..")]`
/// that take a path in a string literal.
pub(crate) fn path_literal(path: &syn::Path) -> String {
    let segments: Vec<String> = path
        .segments
        .iter()
        .map(|segment| segment.ident.to_string())
        .collect();
    let leading = if path.leading_colon.is_some() {
        "::"
    } else {
        ""
    };
    format!("{leading}{}", segments.join("::"))
}

#[cfg(test)]
mod tests {
    use super::{from_found, path_literal, resolve};
    use proc_macro_crate::FoundCrate;
    use quote::ToTokens;

    fn render(path: &syn::Path) -> String {
        path.to_token_stream().to_string()
    }

    #[test]
    fn the_library_itself_is_fastmcp() {
        assert_eq!(
            render(&from_found::<()>(Ok(FoundCrate::Itself))),
            ":: fastmcp"
        );
    }

    #[test]
    fn the_unrenamed_dependency_is_fastmcp() {
        let found = Ok::<_, ()>(FoundCrate::Name("fastmcp_rs".to_owned()));

        assert_eq!(render(&from_found(found)), ":: fastmcp");
    }

    #[test]
    fn a_renamed_dependency_uses_its_new_name() {
        let found = Ok::<_, ()>(FoundCrate::Name("fm".to_owned()));

        assert_eq!(render(&from_found(found)), ":: fm");
    }

    #[test]
    fn a_failed_lookup_is_fastmcp() {
        assert_eq!(render(&from_found(Err(()))), ":: fastmcp");
    }

    #[test]
    fn an_override_wins() {
        let path: syn::LitStr = syn::parse_quote!("my_crate::reexported::fastmcp");

        assert_eq!(
            render(&resolve(Some(&path)).unwrap()),
            "my_crate :: reexported :: fastmcp"
        );
    }

    #[test]
    fn an_override_must_be_a_path() {
        let path: syn::LitStr = syn::parse_quote!("not a path");

        assert!(resolve(Some(&path)).is_err());
    }

    #[test]
    fn this_crate_does_not_depend_on_the_library() {
        assert_eq!(render(&resolve(None).unwrap()), ":: fastmcp");
    }

    #[test]
    fn a_path_renders_for_string_attributes() {
        let path: syn::Path = syn::parse_quote!(::fastmcp::__private::serde);

        assert_eq!(path_literal(&path), "::fastmcp::__private::serde");
    }

    #[test]
    fn a_relative_path_renders_without_leading_colons() {
        let path: syn::Path = syn::parse_quote!(crate::fastmcp);

        assert_eq!(path_literal(&path), "crate::fastmcp");
    }
}
