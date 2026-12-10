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

mod crate_path;
mod params;
mod prompt;
mod resource;
mod tool;

/// Registers a function as an MCP tool.
#[proc_macro_attribute]
pub fn tool(attr: TokenStream, item: TokenStream) -> TokenStream {
    tool::expand(attr.into(), item.into())
        .unwrap_or_else(syn::Error::into_compile_error)
        .into()
}

/// Registers a function as an MCP resource or resource template.
#[proc_macro_attribute]
pub fn resource(attr: TokenStream, item: TokenStream) -> TokenStream {
    resource::expand(attr.into(), item.into())
        .unwrap_or_else(syn::Error::into_compile_error)
        .into()
}

/// Registers a function as an MCP prompt.
#[proc_macro_attribute]
pub fn prompt(attr: TokenStream, item: TokenStream) -> TokenStream {
    prompt::expand(attr.into(), item.into())
        .unwrap_or_else(syn::Error::into_compile_error)
        .into()
}
