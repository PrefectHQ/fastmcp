//! Background tasks for fastmcp-sdk servers, the port of Python `FastMCP`'s
//! `fastmcp-tasks` package: the `io.modelcontextprotocol/tasks` extension
//! (SEP-2663) on a [docket](https://github.com/chrisguidry/docket).
//!
//! A tool declares that its calls run as tasks with `#[tool(task)]` or
//! [`Tool::task`](fastmcp::tools::Tool::task), and the server registers a
//! [`TasksExtension`].  A call that runs as a task is answered at once with
//! the task; the client polls `tasks/get` until it ends, answers its input
//! requests with `tasks/update`, and may cancel it with `tasks/cancel`.
//!
//! ```
//! use fastmcp::{FastMCP, tool};
//! use fastmcp_tasks::TasksExtension;
//!
//! /// Counts the rows of a month's report.
//! #[tool(task)]
//! async fn report(month: String) -> String {
//!     format!("report for {month}")
//! }
//!
//! let mcp = FastMCP::new("reports")
//!     .tool(fastmcp::tools::of::<report>())
//!     .extension(TasksExtension::new().url("memory://"));
//! # let _ = mcp;
//! ```
//!
//! Each run of the tool is a docket task, on `memory://` in this process
//! by default, as in Python, or on `redis://` across replicas.

mod extension;
mod ids;
mod leg;
mod methods;
mod store;

pub use extension::TasksExtension;
pub use fastmcp::protocol::TASKS_EXTENSION_ID;

#[cfg(doctest)]
mod doc_examples;
