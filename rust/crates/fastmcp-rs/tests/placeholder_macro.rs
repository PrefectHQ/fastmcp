//! Checks that the macros crate's re-exported attribute works from a
//! downstream crate, the way users will apply it.

#[fastmcp::placeholder]
fn annotated() -> u8 {
    7
}

#[test]
fn placeholder_leaves_the_function_unchanged() {
    assert_eq!(annotated(), 7);
}
