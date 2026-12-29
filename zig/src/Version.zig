//! The version of a component, read once, and ordered as python FastMCP
//! orders them: PEP 440 versions (a leading `v` ignored), then any other
//! string, alphabetically. A component without a version comes before all of
//! them, which is why the functions here take optional ones.

const Version = @This();

const std = @import("std");
const Order = std.math.Order;
const Allocator = std.mem.Allocator;

/// As it was written.
text: []const u8,
/// Null when it is none; slices of `text`.
pep440: ?Pep440,

/// Any text is a version. It is borrowed.
pub fn parse(text: []const u8) Version {
    return .{ .text = text, .pep440 = .parse(withoutPrefix(text)) };
}

pub fn clone(v: Version, arena: Allocator) Allocator.Error!Version {
    return .parse(try arena.dupe(u8, v.text));
}

pub fn format(v: Version, w: *std.Io.Writer) std.Io.Writer.Error!void {
    return w.writeAll(v.text);
}

/// Equal ones may be spelled differently (`1` and `v1.0`).
pub fn order(a: ?Version, b: ?Version) Order {
    const x = a orelse return if (b == null) .eq else .lt;
    const y = b orelse return .gt;
    if (x.pep440) |p| return if (y.pep440) |q| p.order(q) else .lt;
    return if (y.pep440 != null) .gt else std.mem.order(u8, x.text, y.text);
}

/// `order`, with equal versions ordered by their spelling, so that which of
/// them is highest does not depend on the order they were added in.
pub fn orderStable(a: ?Version, b: ?Version) Order {
    const by_version = order(a, b);
    if (by_version != .eq or a == null) return by_version;
    return std.mem.order(u8, a.?.text, b.?.text);
}

/// Whether both are spelled alike, or neither is there.
pub fn same(a: ?Version, b: ?Version) bool {
    const x = a orelse return b == null;
    const y = b orelse return false;
    return std.mem.eql(u8, x.text, y.text);
}

/// Which versions of a component a request or a rule is about.
pub const Range = struct {
    /// Exactly this version. `gte` and `lt` are then ignored.
    eq: ?Version = null,
    /// This version or later.
    gte: ?Version = null,
    /// Before this version.
    lt: ?Version = null,

    /// What a request that names `version`, or none, is about.
    pub fn exactly(version: ?Version) ?Range {
        return if (version) |v| .{ .eq = v } else null;
    }

    /// Whether `version` fits. One without a version fits any range when
    /// looking a component up, and none when a rule picks components by
    /// version, so the caller says which (`unversioned`).
    pub fn matches(range: Range, version: ?Version, unversioned: bool) bool {
        const v = version orelse return unversioned;
        if (range.eq) |eq| return order(v, eq) == .eq;
        if (range.gte) |gte| if (order(v, gte) == .lt) return false;
        if (range.lt) |lt| if (order(v, lt) != .lt) return false;
        return true;
    }

    pub fn eql(a: Range, b: Range) bool {
        return same(a.eq, b.eq) and same(a.gte, b.gte) and same(a.lt, b.lt);
    }

    pub fn clone(range: Range, arena: Allocator) Allocator.Error!Range {
        return .{
            .eq = if (range.eq) |v| try v.clone(arena) else null,
            .gte = if (range.gte) |v| try v.clone(arena) else null,
            .lt = if (range.lt) |v| try v.clone(arena) else null,
        };
    }
};

fn withoutPrefix(version: []const u8) []const u8 {
    return std.mem.trimStart(u8, version, "v");
}

/// A PEP 440 version, as slices of its text. Numbers are kept as digits, so
/// none is too large.
const Pep440 = struct {
    epoch: []const u8 = "0",
    release: []const u8,
    pre: ?Pre = null,
    post: ?[]const u8 = null,
    dev: ?[]const u8 = null,
    local: ?[]const u8 = null,

    const Pre = struct {
        stage: enum(u2) { alpha, beta, candidate },
        number: []const u8,
    };

    fn parse(text: []const u8) ?Pep440 {
        var p: Parser = .{ .rest = std.mem.trim(u8, text, " \t\n\r\x0b\x0c") };
        if (p.rest.len > 0 and (p.rest[0] == 'v' or p.rest[0] == 'V')) p.rest = p.rest[1..];
        const whole = p.rest;
        var v: Pep440 = .{ .release = undefined };

        var first = p.digits() orelse return null;
        if (p.take("!")) {
            v.epoch = first;
            first = p.digits() orelse return null;
        }
        const from = p.rest.len;
        var left = from;
        while (p.rest.len > 1 and p.rest[0] == '.' and std.ascii.isDigit(p.rest[1])) {
            p.rest = p.rest[1..];
            _ = p.digits();
            left = p.rest.len;
        }
        v.release = whole[whole.len - from - first.len ..][0 .. first.len + from - left];

        if (p.tag(&.{ "alpha", "a" })) |n| {
            v.pre = .{ .stage = .alpha, .number = n };
        } else if (p.tag(&.{ "beta", "b" })) |n| {
            v.pre = .{ .stage = .beta, .number = n };
        } else if (p.tag(&.{ "preview", "pre", "rc", "c" })) |n| {
            v.pre = .{ .stage = .candidate, .number = n };
        }
        if (p.rest.len > 1 and p.rest[0] == '-' and std.ascii.isDigit(p.rest[1])) {
            p.rest = p.rest[1..];
            v.post = p.digits();
        } else v.post = p.tag(&.{ "post", "rev", "r" });
        v.dev = p.tag(&.{"dev"});
        if (p.take("+")) {
            const local = p.rest;
            var alnum = false;
            for (local) |c| switch (c) {
                '.', '-', '_' => {
                    if (!alnum) return null;
                    alnum = false;
                },
                else => {
                    if (!std.ascii.isAlphanumeric(c)) return null;
                    alnum = true;
                },
            };
            if (!alnum) return null;
            v.local = local;
            p.rest = "";
        }
        return if (p.rest.len == 0) v else null;
    }

    fn order(a: Pep440, b: Pep440) Order {
        const epoch = number(a.epoch, b.epoch);
        if (epoch != .eq) return epoch;

        var x = std.mem.splitScalar(u8, a.release, '.');
        var y = std.mem.splitScalar(u8, b.release, '.');
        while (true) {
            const i = x.next();
            const j = y.next();
            if (i == null and j == null) break;
            const part = number(i orelse "0", j orelse "0");
            if (part != .eq) return part;
        }

        // A development release of a final version comes before its
        // prereleases; a final one after them.
        const pre = std.math.order(a.preRank(), b.preRank());
        if (pre != .eq) return pre;
        if (a.pre) |p| if (b.pre) |q| {
            const n = number(p.number, q.number);
            if (n != .eq) return n;
        };
        const post = optional(a.post, b.post, .lt);
        if (post != .eq) return post;
        const dev = optional(a.dev, b.dev, .gt);
        if (dev != .eq) return dev;
        return locals(a.local, b.local);
    }

    fn preRank(v: Pep440) u3 {
        if (v.pre) |p| return 1 + @as(u3, @backingInt(p.stage));
        return if (v.post == null and v.dev != null) 0 else 4;
    }

    /// Two numbers, where a missing one is `absent` than any.
    fn optional(a: ?[]const u8, b: ?[]const u8, absent: Order) Order {
        const x = a orelse return if (b == null) .eq else absent;
        const y = b orelse return absent.invert();
        return number(x, y);
    }

    fn locals(a: ?[]const u8, b: ?[]const u8) Order {
        var x = std.mem.tokenizeAny(u8, a orelse "", ".-_");
        var y = std.mem.tokenizeAny(u8, b orelse "", ".-_");
        while (true) {
            const i = x.next() orelse return if (y.next() == null) .eq else .lt;
            const j = y.next() orelse return .gt;
            const i_number = isNumber(i);
            const j_number = isNumber(j);
            const part: Order = if (i_number and j_number)
                number(i, j)
            else if (i_number != j_number)
                (if (i_number) .gt else .lt)
            else
                std.ascii.orderIgnoreCase(i, j);
            if (part != .eq) return part;
        }
    }

    fn isNumber(text: []const u8) bool {
        for (text) |c| if (!std.ascii.isDigit(c)) return false;
        return true;
    }

    fn number(a: []const u8, b: []const u8) Order {
        const x = std.mem.trimStart(u8, a, "0");
        const y = std.mem.trimStart(u8, b, "0");
        const by_length = std.math.order(x.len, y.len);
        return if (by_length != .eq) by_length else std.mem.order(u8, x, y);
    }

    const Parser = struct {
        rest: []const u8,

        fn take(p: *Parser, text: []const u8) bool {
            if (!std.ascii.startsWithIgnoreCase(p.rest, text)) return false;
            p.rest = p.rest[text.len..];
            return true;
        }

        fn separator(p: *Parser) void {
            if (p.rest.len > 0 and std.mem.indexOfScalar(u8, "._-", p.rest[0]) != null) p.rest = p.rest[1..];
        }

        fn digits(p: *Parser) ?[]const u8 {
            var n: usize = 0;
            while (n < p.rest.len and std.ascii.isDigit(p.rest[n])) n += 1;
            if (n == 0) return null;
            defer p.rest = p.rest[n..];
            return p.rest[0..n];
        }

        /// `.name.number` and its looser spellings; no number is 0.
        fn tag(p: *Parser, names: []const []const u8) ?[]const u8 {
            const before = p.rest;
            p.separator();
            for (names) |name| if (p.take(name)) {
                p.separator();
                return p.digits() orelse "0";
            };
            p.rest = before;
            return null;
        }
    };
};

const testing = std.testing;

/// Sorted by python FastMCP's `compare_versions`; a row's versions are equal.
const ascending = [_][]const ?[]const u8{
    &.{null},
    &.{ "1.0dev", "1.0.dev." },
    &.{"1.0.dev1"},
    &.{ "1.0a", "1.0a-" },
    &.{"1.0a1.dev1"},
    &.{ "1a1", "1.0a1", "1.0.alpha.1", "1.0a-1" },
    &.{ "1.0-beta2", "1.0b2" },
    &.{ "1.0rc1", "1.0c1", "1.0pre1", "1.0-preview_1" },
    &.{ "1", "1.0", "v1", "V1", "vv1", "1.0.0", "0!1", " 1.0 " },
    &.{ "1.0+abc", "1.0+ABC" },
    &.{"1.0+abc.1"},
    &.{"1.0+v_1-2"},
    &.{"1.0+1"},
    &.{"1.0+1.2"},
    &.{ "1.0.post", "1.0post." },
    &.{"1.0.post1.dev2"},
    &.{ "1.0.post1", "1.0-1" },
    &.{"1.0.rev2"},
    &.{"1.0r3"},
    &.{"1.0.1"},
    &.{"01.2"},
    &.{"1.9"},
    &.{"1.10"},
    &.{"2"},
    &.{"2024.12"},
    &.{"99999999999999999999999998"},
    &.{"99999999999999999999999999"},
    &.{"1!0.5"},
    &.{""},
    &.{"1."},
    &.{"1..0"},
    &.{"1.0+"},
    &.{"1.0+a..b"},
    &.{"1.0--1"},
    &.{"1.0_1"},
    &.{"1.0x"},
    &.{"2025-01-01"},
    &.{"beta"},
    &.{"latest"},
    &.{"r1"},
    &.{"v"},
    &.{"version1"},
};

fn parsed(text: ?[]const u8) ?Version {
    return if (text) |t| .parse(t) else null;
}

test "versions order as python FastMCP orders them" {
    for (ascending, 0..) |lower, i| for (ascending, 0..) |higher, j| {
        const want = std.math.order(i, j);
        for (lower) |a| for (higher) |b| if (order(parsed(a), parsed(b)) != want) {
            std.debug.print("{?s} against {?s}: want {t}, got {t}\n", .{ a, b, want, order(parsed(a), parsed(b)) });
            return error.TestWrongOrder;
        };
    };
}

test "a range fits exact versions and those between" {
    try testing.expect((Range{ .eq = .parse("v1.0") }).matches(.parse("1"), true));
    try testing.expect(!(Range{ .eq = .parse("1.1") }).matches(.parse("1"), true));
    const range: Range = .{ .gte = .parse("1.0"), .lt = .parse("2.0") };
    try testing.expect(range.matches(.parse("1.9"), true));
    try testing.expect(range.matches(.parse("1"), true));
    try testing.expect(!range.matches(.parse("2"), true));
    try testing.expect(range.matches(null, true));
    try testing.expect(!range.matches(null, false));
}

test "equal versions have a highest" {
    try testing.expectEqual(Order.eq, order(.parse("1"), .parse("1.0")));
    try testing.expectEqual(Order.lt, orderStable(.parse("1"), .parse("1.0")));
    try testing.expectEqual(Order.gt, orderStable(.parse("1"), null));
    try testing.expectEqual(Order.eq, orderStable(null, null));
}

test "a version is read at compile time or at run time alike" {
    const known: Version = comptime .parse("v1!2.10.3rc4.post5.dev6+local.7");
    var text: [31]u8 = "v1!2.10.3rc4.post5.dev6+local.7".*;
    const read: Version = .parse(&text);
    try testing.expectEqualDeep(known, read);
    try testing.expectEqualStrings("2.10.3", read.pep440.?.release);
}
