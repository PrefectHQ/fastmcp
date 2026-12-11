//! Attribute arguments that give a value to each of several prompt
//! arguments or template variables by name: `complete(city = cities)` on
//! `#[prompt]` and `#[resource]`, and `argument_titles(city = "City")` on
//! `#[prompt]`.

use proc_macro2::TokenStream;
use quote::{ToTokens, quote};
use syn::ext::IdentExt;
use syn::meta::ParseNestedMeta;
use syn::parse::Parse;

const REPEATED: &str = "this name is given more than once";

/// One `name = value` entry.
pub(crate) struct Entry<T> {
    name: syn::Ident,
    value: T,
}

/// Parses `key(a = .., b = ..)`.
pub(crate) fn parse<T: Parse>(meta: &ParseNestedMeta<'_>) -> syn::Result<Vec<Entry<T>>> {
    let mut entries: Vec<Entry<T>> = Vec::new();
    meta.parse_nested_meta(|entry| {
        let name = entry.path.require_ident()?.clone();
        if entries.iter().any(|seen| seen.name == name) {
            return Err(entry.error(REPEATED));
        }
        let value = entry.value()?.parse()?;
        entries.push(Entry { name, value });
        Ok(())
    })?;
    Ok(entries)
}

/// Errors with `message` on the first entry whose name is not in `known`,
/// so a misspelled name fails to compile instead of being ignored.
pub(crate) fn check<T>(entries: &[Entry<T>], known: &[String], message: &str) -> syn::Result<()> {
    let unknown = entries
        .iter()
        .find(|entry| !known.contains(&entry.name.unraw().to_string()));
    match unknown {
        Some(entry) => Err(syn::Error::new(entry.name.span(), message)),
        None => Ok(()),
    }
}

/// A `.method("name", value)` builder call for each entry.
pub(crate) fn calls<T: ToTokens>(method: &str, entries: &[Entry<T>]) -> TokenStream {
    let method = syn::Ident::new(method, proc_macro2::Span::call_site());
    let calls = entries.iter().map(|Entry { name, value }| {
        let name = name.unraw().to_string();
        quote!(.#method(#name, #value))
    });
    quote!(#(#calls)*)
}
