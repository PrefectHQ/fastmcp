//! Expansion for the `#[resource]` attribute.

use proc_macro2::{Span, TokenStream};

/// Expands `#[resource]`.  Not implemented yet, so it always returns an error.
pub(crate) fn expand(_attr: TokenStream, _item: TokenStream) -> syn::Result<TokenStream> {
    Err(syn::Error::new(
        Span::call_site(),
        "#[resource] is not implemented yet",
    ))
}

#[cfg(test)]
mod tests {
    use super::expand;
    use proc_macro2::TokenStream;

    #[test]
    fn reports_that_it_is_not_implemented() {
        let error = expand(TokenStream::new(), TokenStream::new()).unwrap_err();

        assert_eq!(error.to_string(), "#[resource] is not implemented yet");
    }
}
