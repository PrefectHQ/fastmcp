//! A Redis key-value store for fastmcp-rs, in the key layout and entry format
//! that Python `FastMCP`'s store writes, so the two can share a database.
//!
//! This crate is empty until its workstream lands.

// The skeleton links the dependencies the crate will use, so the
// workspace's license, advisory, and platform builds cover them already.
use fastmcp as _;
use redis as _;
