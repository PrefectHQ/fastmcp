//! Background tasks for fastmcp-rs servers, the port of the Python
//! `fastmcp_tasks` package.  A task-augmented `tools/call` runs on a
//! [docket](https://github.com/chrisguidry/docket) worker, in process with
//! `memory://` or across replicas with `redis://`.
//!
//! This crate is empty until the tasks extension lands.

// The skeleton links the dependencies the extension will use, so the
// workspace's license, advisory, and platform builds cover them already.
use docket as _;
use fastmcp as _;
