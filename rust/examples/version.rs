//! Prints the version of the `fastmcp` library.
//!
//! Run it with `cargo run -p fastmcp-rs-examples --example version`.

#[expect(clippy::print_stdout, reason = "an example reports to the terminal")]
fn main() {
    println!("fastmcp {}", fastmcp::version());
}
