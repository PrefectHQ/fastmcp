//! Property campaigns; see `campaigns.zon`. One test per property.

const args = @import("args.zig");

test "tool-arguments" {
    try args.tools();
}

test "extension-params" {
    try args.extensionParams();
}

test "float-results" {
    try args.floatResults();
}

test "byte-arrays" {
    try args.bytes();
}

test "extension-float-results" {
    try args.extensionFloatResults();
}

test "elicit-answers" {
    try args.elicitation();
}

test "float-overflow" {
    try args.floatOverflows();
}
