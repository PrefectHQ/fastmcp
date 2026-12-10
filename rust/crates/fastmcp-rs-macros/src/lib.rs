//! Procedural macros for [`fastmcp-rs`](https://github.com/prefectlabs/fastmcp-rs).
//!
//! Use these through the `fastmcp` library crate, which re-exports them.
//!
//! Each `#[proc_macro_attribute]` here is a thin entry point that converts
//! between `proc_macro` and `proc_macro2` token streams and calls an
//! expansion function in a submodule.  The `proc_macro` API only works inside
//! the compiler, so unit tests and coverage reach the expansion functions and
//! not these entry points; the coverage run excludes this file.

use proc_macro::TokenStream;

mod placeholder;

/// Returns the item it is applied to without changes.
///
/// This attribute exists so the macros crate has a tested public item while
/// the library's real macros are designed.  It accepts no arguments.
///
/// ```
/// #[fastmcp_rs_macros::placeholder]
/// fn answer() -> u8 {
///     42
/// }
///
/// assert_eq!(answer(), 42);
/// ```
#[proc_macro_attribute]
pub fn placeholder(attr: TokenStream, item: TokenStream) -> TokenStream {
    placeholder::expand(attr.into(), item.into())
        .unwrap_or_else(syn::Error::into_compile_error)
        .into()
}
