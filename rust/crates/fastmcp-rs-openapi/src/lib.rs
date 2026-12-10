//! Builds a fastmcp-rs server from an `OpenAPI` document, the port of Python
//! `FastMCP`'s `FastMCP.from_openapi`.
//!
//! This crate is empty until its workstream lands.

// The skeleton links the dependencies the crate will use, so the
// workspace's license, advisory, and platform builds cover them already.
use fastmcp as _;
use oas3 as _;
use reqwest as _;
