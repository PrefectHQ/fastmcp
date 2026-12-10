//! Expansion for the `#[placeholder]` attribute.

use proc_macro2::TokenStream;
use quote::ToTokens;

/// Parses `item` as a Rust item and returns it unchanged.
///
/// Returns an error spanning the arguments when `attr` is not empty, and a
/// parse error when `item` is not an item.
pub(crate) fn expand(attr: TokenStream, item: TokenStream) -> syn::Result<TokenStream> {
    if !attr.is_empty() {
        return Err(syn::Error::new_spanned(
            attr,
            "#[placeholder] takes no arguments",
        ));
    }
    let item: syn::Item = syn::parse2(item)?;
    Ok(item.into_token_stream())
}

#[cfg(test)]
mod tests {
    use super::expand;
    use proc_macro2::TokenStream;
    use quote::quote;

    #[test]
    fn returns_the_item_unchanged() {
        let item = quote! { fn answer() -> u8 { 42 } };

        let expanded = expand(TokenStream::new(), item.clone()).unwrap();

        assert_eq!(expanded.to_string(), item.to_string());
    }

    #[test]
    fn rejects_arguments() {
        let error = expand(quote! { unexpected }, quote! { fn f() {} }).unwrap_err();

        assert_eq!(error.to_string(), "#[placeholder] takes no arguments");
    }

    #[test]
    fn rejects_input_that_is_not_an_item() {
        let error = expand(TokenStream::new(), quote! { 1 + 1 }).unwrap_err();

        assert!(error.to_string().starts_with("expected one of: `fn`"));
    }
}
