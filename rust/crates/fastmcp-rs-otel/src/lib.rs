//! An OpenTelemetry bridge for fastmcp-rs, the port of Python `FastMCP`'s
//! telemetry: one span per request with the same names and attributes.
//!
//! This crate is empty until its workstream lands.

// The skeleton links the dependencies the crate will use, so the
// workspace's license, advisory, and platform builds cover them already.
use fastmcp as _;
use opentelemetry as _;
use tracing_opentelemetry as _;
