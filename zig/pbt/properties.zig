//! Property campaigns; see `campaigns.zon`. One test per property.

const args = @import("args.zig");
const changes = @import("changes.zig");
const composition = @import("composition.zig");

test "tool-arguments" {
    try args.tools();
}

test "extension-params" {
    try args.extensionParams();
}

test "float-results" {
    try args.floatResults();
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

test "composition" {
    try composition.run();
}

test "tool-changes" {
    try changes.run();
}
