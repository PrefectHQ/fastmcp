//! Signatures against those of python's `cryptography` (testdata/jose.py).

const std = @import("std");
const testing = std.testing;
const jose = @import("jose.zig");
const Allocator = std.mem.Allocator;

const Case = struct {
    alg: jose.Algorithm,
    key: std.json.Value,
    message: []const u8,
    signature: []const u8,
};

fn unhex(a: Allocator, text: []const u8) ![]u8 {
    return std.fmt.hexToBytes(try a.alloc(u8, text.len / 2), text);
}

/// PEM of a key whose point is compressed, which python does not write.
fn compressed(a: Allocator, spki: []const u8, point: []const u8, whole_length: usize) ![]const u8 {
    const less = @as(u8, @intCast(whole_length - point.len));
    const der = try std.mem.concat(a, u8, &.{ spki, point });
    // The sequence's and the bit string's lengths.
    const long = der[1] == 0x81;
    der[if (long) 2 else 1] -= less;
    const at = spki.len - 2;
    if (der[at - 1] == 0x81) {
        // Too short now for the long form.
        std.mem.copyForwards(u8, der[at - 1 ..], der[at..]);
        der[2] -= 1;
        der[at - 1] -= less;
        return pem(a, der[0 .. der.len - 1]);
    }
    der[at] -= less;
    return pem(a, der);
}

fn pem(a: Allocator, der: []const u8) ![]const u8 {
    const encoder = std.base64.standard.Encoder;
    const body = encoder.encode(try a.alloc(u8, encoder.calcSize(der.len)), der);
    return std.fmt.allocPrint(a, "-----BEGIN PUBLIC KEY-----\n{s}\n-----END PUBLIC KEY-----\n", .{body});
}

test "signatures made by cryptography, whole and spoiled" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const cases = try std.json.parseFromSliceLeaky([]const Case, a, @embedFile("testdata/jose.json"), .{});
    var prng: std.Random.DefaultPrng = .init(testing.random_seed);
    const random = prng.random();

    for (cases, 0..) |case, i| {
        errdefer std.debug.print("case {d}: {s}\n", .{ i, @tagName(case.alg) });
        const text = switch (case.key) {
            .string => |s| s,
            .object => |o| blk: {
                const point = try unhex(a, o.get("compressed").?.string);
                break :blk try compressed(a, try unhex(a, o.get("spki").?.string), point, 2 * point.len - 1);
            },
            else => unreachable,
        };
        const key = try jose.Key.fromPem(a, text);
        const message = try unhex(a, case.message);
        const signature = try unhex(a, case.signature);
        try jose.verify(case.alg, &key, message, signature);
        // Each key comes with two messages. One is enough to spoil.
        if (i % 2 == 0) continue;

        const invalid = error.InvalidSignature;
        const longer = try std.mem.concat(a, u8, &.{ message, "x" });
        try testing.expectError(invalid, jose.verify(case.alg, &key, longer, signature));
        try testing.expectError(invalid, jose.verify(case.alg, &key, message, signature[0 .. signature.len - 1]));
        try testing.expectError(invalid, jose.verify(case.alg, &key, message, try std.mem.concat(a, u8, &.{ signature, "\x00" })));
        const spoiled = try a.dupe(u8, signature);
        spoiled[random.uintLessThan(usize, spoiled.len)] ^= @as(u8, 1) << random.int(u3);
        try testing.expectError(invalid, jose.verify(case.alg, &key, message, spoiled));
        @memset(spoiled, 0);
        try testing.expectError(invalid, jose.verify(case.alg, &key, message, spoiled));
        @memset(spoiled, 0xff);
        try testing.expectError(invalid, jose.verify(case.alg, &key, message, spoiled));
        for (std.enums.values(jose.Algorithm)) |other| {
            if (other == case.alg or (other == .EdDSA and case.alg.keyType()[0] == 'O')) continue;
            try testing.expectError(invalid, jose.verify(other, &key, message, signature));
        }
    }
}

test "a spoiled key is refused, or is another key" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const cases = try std.json.parseFromSliceLeaky([]const Case, a, @embedFile("testdata/jose.json"), .{});
    var prng: std.Random.DefaultPrng = .init(testing.random_seed);
    const random = prng.random();
    for (cases) |case| if (case.key == .string) {
        const text = case.key.string;
        try testing.expectError(error.InvalidKey, jose.Key.fromPem(a, text[0..random.uintLessThan(usize, text.len - 30)]));
        const spoiled = try a.dupe(u8, text);
        for (0..3) |_| spoiled[random.uintLessThan(usize, spoiled.len)] = random.int(u8);
        _ = jose.Key.fromPem(a, spoiled) catch continue;
    };
}
