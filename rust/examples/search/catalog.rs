//! Math and text tools available to both search strategies.
use fastmcp::{FastMCP, Json, tool, tools, tools::ToolError};

/// Add two integers.
#[tool]
fn add(a: i64, b: i64) -> i64 {
    a + b
}

/// Multiply two numbers.
#[tool]
fn multiply(x: f64, y: f64) -> f64 {
    x * y
}

/// List the first n Fibonacci numbers that fit in 64 bits.
#[tool]
fn fibonacci(n: usize) -> Result<Json<Vec<u64>>, ToolError> {
    if n > 94 {
        return Err(ToolError::new("at most 94 numbers fit in 64 bits"));
    }
    let mut sequence = vec![0, 1];
    for i in 2..n {
        sequence.push(sequence[i - 1] + sequence[i - 2]);
    }
    sequence.truncate(n);
    Ok(Json(sequence))
}

/// Reverse the characters of a string.
#[tool]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn reverse_string(text: String) -> String {
    text.chars().rev().collect()
}

/// Count words in the supplied text.
#[tool]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn word_count(text: String) -> usize {
    text.split_whitespace().count()
}

/// Convert the text to uppercase.
#[tool]
#[expect(
    clippy::needless_pass_by_value,
    reason = "the macro requires owned arguments"
)]
fn to_uppercase(text: String) -> String {
    text.to_uppercase()
}

pub(super) fn catalog() -> FastMCP {
    FastMCP::new("Search demo").tools(tools![
        add,
        multiply,
        fibonacci,
        reverse_string,
        word_count,
        to_uppercase
    ])
}
