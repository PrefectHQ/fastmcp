//! JSON Web Signatures and keys: what fastmcp needs of RFC 7515, 7517, 7518
//! and 8037 to check tokens. It reads what python FastMCP's library
//! (joserfc) reads and refuses what that refuses.

const std = @import("std");
const json = std.json;
const Allocator = std.mem.Allocator;
const eql = std.mem.eql;
const sha2 = std.crypto.hash.sha2;
const hmac = std.crypto.auth.hmac.sha2;
const Ed25519 = std.crypto.sign.Ed25519;
const curves = @import("jose/curves.zig");

pub const Algorithm = enum {
    HS256,
    HS384,
    HS512,
    RS256,
    RS384,
    RS512,
    PS256,
    PS384,
    PS512,
    ES256,
    ES384,
    ES512,
    /// With an Ed25519 or an Ed448 key.
    EdDSA,
    Ed25519,
    Ed448,

    /// The `kty` of its keys.
    pub fn keyType(a: Algorithm) []const u8 {
        return switch (a) {
            .HS256, .HS384, .HS512 => "oct",
            .RS256, .RS384, .RS512, .PS256, .PS384, .PS512 => "RSA",
            .ES256, .ES384, .ES512 => "EC",
            .EdDSA, .Ed25519, .Ed448 => "OKP",
        };
    }

    pub fn symmetric(a: Algorithm) bool {
        return switch (a) {
            .HS256, .HS384, .HS512 => true,
            else => false,
        };
    }
};

const P256 = std.crypto.sign.ecdsa.EcdsaP256Sha256;
const P384 = std.crypto.sign.ecdsa.EcdsaP384Sha384;

/// What a signature is checked with. A plain value, apart from `secret`,
/// which is borrowed.
pub const Key = union(enum) {
    secret: []const u8,
    rsa: Rsa,
    p256: P256.PublicKey,
    p384: P384.PublicKey,
    p521: curves.P521.PublicKey,
    ed25519: Ed25519.PublicKey,
    ed448: curves.Ed448.PublicKey,

    pub const Error = error{InvalidKey};

    /// The key in a PEM block: a public key, or a certificate's.
    pub fn fromPem(arena: Allocator, text: []const u8) (Allocator.Error || Error)!Key {
        const begin = "-----BEGIN ";
        const start = std.mem.indexOf(u8, text, begin) orelse return error.InvalidKey;
        const label_end = std.mem.indexOfPos(u8, text, start + begin.len, "-----") orelse return error.InvalidKey;
        const label = text[start + begin.len .. label_end];
        const end = std.mem.indexOfPos(u8, text, label_end + 5, "-----END ") orelse return error.InvalidKey;
        const decoder = std.base64.standard.decoderWithIgnore(" \t\r\n");
        const body = text[label_end + 5 .. end];
        const der = try arena.alloc(u8, decoder.calcSizeUpperBound(body.len));
        const bytes = der[0 .. decoder.decode(der, body) catch return error.InvalidKey];
        if (eql(u8, label, "PUBLIC KEY")) return fromSpki(bytes);
        if (eql(u8, label, "RSA PUBLIC KEY")) return .{ .rsa = try .fromDer(bytes) };
        if (eql(u8, label, "CERTIFICATE")) {
            var outer: Der = .{ .rest = bytes };
            var certificate: Der = .{ .rest = try outer.take(0x30) };
            var fields: Der = .{ .rest = try certificate.take(0x30) };
            if (fields.rest.len > 0 and fields.rest[0] == 0xa0) _ = try fields.take(0xa0);
            _ = try fields.take(0x02); // serial number
            for (0..4) |_| _ = try fields.take(0x30); // algorithm, issuer, validity, subject
            return fromSpki(fields.rest);
        }
        return error.InvalidKey;
    }

    /// A `SubjectPublicKeyInfo`, possibly with more after it.
    fn fromSpki(bytes: []const u8) Error!Key {
        var outer: Der = .{ .rest = bytes };
        var info: Der = .{ .rest = try outer.take(0x30) };
        var algorithm: Der = .{ .rest = try info.take(0x30) };
        const oid = try algorithm.take(0x06);
        const bits = try info.take(0x03);
        if (bits.len == 0 or bits[0] != 0) return error.InvalidKey;
        const key = bits[1..];
        if (eql(u8, oid, "\x2a\x86\x48\x86\xf7\x0d\x01\x01\x01")) return .{ .rsa = try .fromDer(key) };
        if (eql(u8, oid, "\x2b\x65\x70")) return ed25519From(key);
        if (eql(u8, oid, "\x2b\x65\x71")) return ed448From(key);
        if (!eql(u8, oid, "\x2a\x86\x48\xce\x3d\x02\x01")) return error.InvalidKey;
        const curve = try algorithm.take(0x06);
        if (eql(u8, curve, "\x2a\x86\x48\xce\x3d\x03\x01\x07")) return .{ .p256 = P256.PublicKey.fromSec1(key) catch return error.InvalidKey };
        if (eql(u8, curve, "\x2b\x81\x04\x00\x22")) return .{ .p384 = P384.PublicKey.fromSec1(key) catch return error.InvalidKey };
        if (eql(u8, curve, "\x2b\x81\x04\x00\x23")) return .{ .p521 = try .fromSec1(key) };
        return error.InvalidKey;
    }

    fn ed25519From(bytes: []const u8) Error!Key {
        if (bytes.len != Ed25519.PublicKey.encoded_length) return error.InvalidKey;
        return .{ .ed25519 = Ed25519.PublicKey.fromBytes(bytes[0..Ed25519.PublicKey.encoded_length].*) catch return error.InvalidKey };
    }

    fn ed448From(bytes: []const u8) Error!Key {
        if (bytes.len != curves.Ed448.key_length) return error.InvalidKey;
        return .{ .ed448 = try .fromBytes(bytes[0..curves.Ed448.key_length].*) };
    }

    /// The public part of a JSON Web Key of type RSA, EC or OKP.
    pub fn fromJwk(jwk: json.ObjectMap) Error!Key {
        try checkJwk(jwk);
        var buffers: [2][max_rsa_bytes + 8]u8 = undefined;
        const kty = jwk.get("kty").?.string;
        if (eql(u8, kty, "RSA")) return .{ .rsa = try .fromParts(try member(jwk, "n", &buffers[0]), try member(jwk, "e", &buffers[1])) };
        const crv = jwk.get("crv").?.string;
        const x = try member(jwk, "x", &buffers[0]);
        if (eql(u8, kty, "OKP")) {
            if (eql(u8, crv, "Ed25519")) return ed25519From(x);
            if (eql(u8, crv, "Ed448")) return ed448From(x);
            return error.InvalidKey;
        }
        const y = try member(jwk, "y", &buffers[1]);
        if (eql(u8, crv, "P-256")) return .{ .p256 = P256.PublicKey.fromSec1(&try sec1(32, x, y)) catch return error.InvalidKey };
        if (eql(u8, crv, "P-384")) return .{ .p384 = P384.PublicKey.fromSec1(&try sec1(48, x, y)) catch return error.InvalidKey };
        if (eql(u8, crv, "P-521")) return .{ .p521 = try .fromSec1(&try sec1(66, x, y)) };
        return error.InvalidKey;
    }

    /// Coordinates are numbers, so zeros may lead them or be left out.
    fn sec1(comptime size: usize, x: []const u8, y: []const u8) Error![1 + 2 * size]u8 {
        var out: [1 + 2 * size]u8 = @splat(0);
        out[0] = 4;
        for ([_][]const u8{ x, y }, 1..) |coordinate, i| {
            const digits = std.mem.trimStart(u8, coordinate, "\x00");
            if (digits.len > size) return error.InvalidKey;
            @memcpy(out[1 + i * size - digits.len ..][0..digits.len], digits);
        }
        return out;
    }

    fn member(jwk: json.ObjectMap, name: []const u8, buffer: []u8) Error![]const u8 {
        return decodeInto(buffer, jwk.get(name).?.string) catch error.InvalidKey;
    }
};

/// The checks joserfc makes of a key's members, whatever the key is for.
fn checkJwk(jwk: json.ObjectMap) Key.Error!void {
    const signing = [_][]const u8{ "sign", "verify" };
    const encrypting = [_][]const u8{ "encrypt", "decrypt", "wrapKey", "unwrapKey", "deriveKey", "deriveBits" };
    const kty = jwk.get("kty") orelse return error.InvalidKey;
    for ([_][]const u8{ "kty", "alg", "kid", "x5t", "x5t#S256" }) |name| if (jwk.get(name)) |v| if (v != .string) return error.InvalidKey;
    if (jwk.get("x5u")) |v| if (!isUrl(v)) return error.InvalidKey;
    if (jwk.get("x5c")) |v| if (!isStrings(v)) return error.InvalidKey;
    if (jwk.get("use")) |v| if (!isOneOf(v, &.{ "sig", "enc" })) return error.InvalidKey;
    if (jwk.get("key_ops")) |v| if (!isOneOf(v, &(signing ++ encrypting))) return error.InvalidKey;

    const names: []const []const u8, const required: usize = if (eql(u8, kty.string, "RSA"))
        .{ &.{ "n", "e", "d", "p", "q", "dp", "dq", "qi" }, 2 }
    else if (eql(u8, kty.string, "EC"))
        .{ &.{ "crv", "x", "y", "d" }, 3 }
    else if (eql(u8, kty.string, "OKP"))
        .{ &.{ "crv", "x", "d" }, 2 }
    else
        return error.InvalidKey;
    for (names, 0..) |name, i| {
        const value = jwk.get(name) orelse if (i < required) return error.InvalidKey else continue;
        if (value != .string) return error.InvalidKey;
    }
    if (eql(u8, kty.string, "RSA") and jwk.contains("oth")) return error.InvalidKey;

    const use = jwk.get("use") orelse return;
    const ops = jwk.get("key_ops") orelse return;
    if (use != .string or ops != .array) return error.InvalidKey;
    const allowed: []const []const u8 = if (eql(u8, use.string, "sig")) &signing else &encrypting;
    for (ops.array.items) |op| if (!isOneOf(op, allowed)) return error.InvalidKey;
}

fn isOneOf(value: json.Value, choices: []const []const u8) bool {
    switch (value) {
        .string => |s| {
            for (choices) |c| if (eql(u8, c, s)) return true;
            return false;
        },
        .array => |a| {
            for (a.items) |item| if (item != .string or !isOneOf(item, choices)) return false;
            return true;
        },
        else => return false,
    }
}

fn isUrl(value: json.Value) bool {
    return value == .string and (std.mem.startsWith(u8, value.string, "http://") or std.mem.startsWith(u8, value.string, "https://"));
}

fn isStrings(value: json.Value) bool {
    if (value != .array) return false;
    for (value.array.items) |item| if (item != .string) return false;
    return true;
}

/// DER, as far as keys need it.
const Der = struct {
    rest: []const u8,

    /// The contents of the next element, which must have this tag.
    fn take(d: *Der, tag: u8) Key.Error![]const u8 {
        if (d.rest.len < 2 or d.rest[0] != tag) return error.InvalidKey;
        var length: usize = d.rest[1];
        var start: usize = 2;
        if (length >= 0x80) {
            const size = length & 0x7f;
            if (size == 0 or size > 3 or d.rest.len < 2 + size) return error.InvalidKey;
            length = 0;
            for (d.rest[2..][0..size]) |byte| length = length << 8 | byte;
            start += size;
        }
        if (d.rest.len - start < length) return error.InvalidKey;
        defer d.rest = d.rest[start + length ..];
        return d.rest[start..][0..length];
    }
};

const max_rsa_bits = 8192;
const max_rsa_bytes = max_rsa_bits / 8;

/// An RSA public key of 1024 to 8192 bits. std's takes up to 4096 and only
/// the lengths of TLS.
const Rsa = struct {
    n: Modulus,
    e: u32,

    const Modulus = std.crypto.ff.Modulus(max_rsa_bits);

    /// A `RSAPublicKey` of PKCS #1.
    fn fromDer(bytes: []const u8) Key.Error!Rsa {
        var outer: Der = .{ .rest = bytes };
        var numbers: Der = .{ .rest = try outer.take(0x30) };
        const n = try numbers.take(0x02);
        return fromParts(n, try numbers.take(0x02));
    }

    fn fromParts(n: []const u8, e: []const u8) Key.Error!Rsa {
        const modulus = std.mem.trimStart(u8, n, "\x00");
        const exponent = std.mem.trimStart(u8, e, "\x00");
        if (modulus.len < 128 or modulus.len > max_rsa_bytes or exponent.len > 4) return error.InvalidKey;
        var small: u32 = 0;
        for (exponent) |byte| small = small << 8 | byte;
        if (small < 3 or small & 1 == 0) return error.InvalidKey;
        return .{ .n = Modulus.fromBytes(modulus, .big) catch return error.InvalidKey, .e = small };
    }

    /// The message the signature was made from, still encoded.
    fn open(key: *const Rsa, signature: []const u8, out: *[max_rsa_bytes]u8) Invalid![]const u8 {
        const size = @divCeil(key.n.bits(), 8);
        if (signature.len != size) return error.InvalidSignature;
        const s = Modulus.Fe.fromBytes(key.n, signature, .big) catch return error.InvalidSignature;
        var exponent: [4]u8 = undefined;
        std.mem.writeInt(u32, &exponent, key.e, .big);
        const opened = key.n.powWithEncodedPublicExponent(s, &exponent, .big) catch return error.InvalidSignature;
        opened.toBytes(out[0..size], .big) catch return error.InvalidSignature;
        return out[0..size];
    }

    /// RSASSA-PKCS1-v1_5.
    fn verify(key: *const Rsa, comptime Hash: type, signature: []const u8, message: []const u8) Invalid!void {
        const prefix = "\x30" ++ .{0x11 + Hash.digest_length} ++ "\x30\x0d\x06\x09\x60\x86\x48\x01\x65\x03\x04\x02" ++ .{switch (Hash) {
            sha2.Sha256 => 1,
            sha2.Sha384 => 2,
            sha2.Sha512 => 3,
            else => comptime unreachable,
        }} ++ "\x05\x00\x04" ++ .{Hash.digest_length};
        var buffer: [max_rsa_bytes]u8 = undefined;
        const encoded = try key.open(signature, &buffer);
        // Built whole and compared, so that nothing in it goes unread.
        var want: [max_rsa_bytes]u8 = undefined;
        const hash_at = encoded.len - Hash.digest_length;
        const prefix_at = hash_at - prefix.len;
        @memset(want[0..prefix_at], 0xff);
        want[0] = 0;
        want[1] = 1;
        want[prefix_at - 1] = 0;
        @memcpy(want[prefix_at..hash_at], prefix);
        Hash.hash(message, want[hash_at..][0..Hash.digest_length], .{});
        if (!eql(u8, encoded, want[0..encoded.len])) return error.InvalidSignature;
    }

    /// RSASSA-PSS with a salt as long as the hash.
    fn verifyPss(key: *const Rsa, comptime Hash: type, signature: []const u8, message: []const u8) Invalid!void {
        const h_len = Hash.digest_length;
        var buffer: [max_rsa_bytes]u8 = undefined;
        var encoded = try key.open(signature, &buffer);
        const bits = key.n.bits() - 1;
        if (bits % 8 == 0) {
            if (encoded[0] != 0) return error.InvalidSignature;
            encoded = encoded[1..];
        }
        if (encoded.len < 2 * h_len + 2 or encoded[encoded.len - 1] != 0xbc) return error.InvalidSignature;
        const db_len = encoded.len - h_len - 1;
        const h = encoded[db_len..][0..h_len];
        const unused: u3 = @intCast(8 * encoded.len - bits);
        if (encoded[0] & ~(@as(u8, 0xff) >> unused) != 0) return error.InvalidSignature;

        var db: [max_rsa_bytes]u8 = undefined;
        var block: [h_len]u8 = undefined;
        for (0..db_len) |i| {
            if (i % h_len == 0) {
                var mask: Hash = .init(.{});
                mask.update(h);
                mask.update(&std.mem.toBytes(std.mem.nativeToBig(u32, @intCast(i / h_len))));
                mask.final(&block);
            }
            db[i] = encoded[i] ^ block[i % h_len];
        }
        db[0] &= @as(u8, 0xff) >> unused;
        const salt_at = db_len - h_len;
        for (db[0 .. salt_at - 1]) |byte| if (byte != 0) return error.InvalidSignature;
        if (db[salt_at - 1] != 1) return error.InvalidSignature;

        var digest: [h_len]u8 = undefined;
        Hash.hash(message, &digest, .{});
        var again: Hash = .init(.{});
        again.update(&@as([8]u8, @splat(0)));
        again.update(&digest);
        again.update(db[salt_at..db_len]);
        again.final(&digest);
        if (!eql(u8, &digest, h)) return error.InvalidSignature;
    }
};

pub const Invalid = error{InvalidSignature};

/// Checks `signature` over `message`. A key of another kind than
/// `algorithm`'s is an invalid signature.
pub fn verify(algorithm: Algorithm, key: *const Key, message: []const u8, signature: []const u8) Invalid!void {
    switch (algorithm) {
        inline .HS256, .HS384, .HS512 => |a| {
            const Mac = switch (a) {
                .HS256 => hmac.HmacSha256,
                .HS384 => hmac.HmacSha384,
                else => hmac.HmacSha512,
            };
            if (key.* != .secret or signature.len != Mac.mac_length) return error.InvalidSignature;
            var mac: [Mac.mac_length]u8 = undefined;
            Mac.create(&mac, message, key.secret);
            if (!std.crypto.timing_safe.eql([Mac.mac_length]u8, mac, signature[0..Mac.mac_length].*)) return error.InvalidSignature;
        },
        inline .RS256, .RS384, .RS512, .PS256, .PS384, .PS512 => |a| {
            const Hash = switch (a) {
                .RS256, .PS256 => sha2.Sha256,
                .RS384, .PS384 => sha2.Sha384,
                else => sha2.Sha512,
            };
            if (key.* != .rsa) return error.InvalidSignature;
            switch (a) {
                .RS256, .RS384, .RS512 => return key.rsa.verify(Hash, signature, message),
                else => return key.rsa.verifyPss(Hash, signature, message),
            }
        },
        inline .ES256, .ES384 => |a| {
            const Scheme, const name = if (a == .ES256) .{ P256, "p256" } else .{ P384, "p384" };
            if (key.* != @field(std.meta.Tag(Key), name) or signature.len != Scheme.Signature.encoded_length) return error.InvalidSignature;
            Scheme.Signature.fromBytes(signature[0..Scheme.Signature.encoded_length].*).verify(message, @field(key, name)) catch return error.InvalidSignature;
        },
        .ES512 => {
            const length = 2 * curves.P521.coordinate_length;
            if (key.* != .p521 or signature.len != length) return error.InvalidSignature;
            return curves.P521.verify(signature[0..length].*, message, key.p521);
        },
        .EdDSA, .Ed25519, .Ed448 => switch (key.*) {
            .ed25519 => |public| {
                const length = Ed25519.Signature.encoded_length;
                if (algorithm == .Ed448 or signature.len != length) return error.InvalidSignature;
                Ed25519.Signature.fromBytes(signature[0..length].*).verify(message, public) catch return error.InvalidSignature;
            },
            .ed448 => |public| {
                const length = curves.Ed448.signature_length;
                if (algorithm == .Ed25519 or signature.len != length) return error.InvalidSignature;
                return curves.Ed448.verify(signature[0..length].*, message, public);
            },
            else => return error.InvalidSignature,
        },
    }
}

/// A compact JWS, taken apart. Its signature is not checked yet.
pub const Jws = struct {
    header: json.ObjectMap,
    payload: []const u8,
    /// What was signed.
    message: []const u8,
    signature: []const u8,

    pub const Error = Allocator.Error || error{Malformed};

    /// The limits of joserfc. A signature of 4096 bits takes 683 characters.
    const max_header = 512;
    const max_payload = 128_000;
    const max_signature = 1024;

    /// Reads `token` and checks its header, in `arena`.
    pub fn parse(arena: Allocator, token: []const u8) Error!Jws {
        if (token.len > max_header + max_payload + max_signature + 2) return error.Malformed;
        var parts = std.mem.splitScalar(u8, token, '.');
        const header_text = parts.next().?;
        const payload_text = parts.next() orelse return error.Malformed;
        const signature_text = parts.next() orelse return error.Malformed;
        if (parts.next() != null) return error.Malformed;
        if (header_text.len > max_header or payload_text.len > max_payload or signature_text.len > max_signature) return error.Malformed;

        const header = try parseObject(arena, try decode(arena, header_text));
        try checkHeader(header);
        // RFC 7797: the payload is signed and sent as it is.
        const plain = if (header.get("b64")) |b| !b.bool else false;
        return .{
            .header = header,
            .payload = if (plain) payload_text else try decode(arena, payload_text),
            .message = token[0 .. header_text.len + 1 + payload_text.len],
            .signature = try decode(arena, signature_text),
        };
    }

    pub fn string(jws: *const Jws, name: []const u8) ?[]const u8 {
        const value = jws.header.get(name) orelse return null;
        return if (value == .string) value.string else null;
    }

    const known = [_][]const u8{ "alg", "b64", "crit", "cty", "jku", "jwk", "kid", "typ", "x5c", "x5t", "x5t#S256", "x5u" };

    fn checkHeader(header: json.ObjectMap) error{Malformed}!void {
        if (!header.contains("alg")) return error.Malformed;
        for ([_][]const u8{ "alg", "cty", "kid", "typ", "x5t", "x5t#S256" }) |name| if (header.get(name)) |v| if (v != .string) return error.Malformed;
        for ([_][]const u8{ "jku", "x5u" }) |name| if (header.get(name)) |v| if (!isUrl(v)) return error.Malformed;
        if (header.get("jwk")) |v| if (v != .object) return error.Malformed;
        if (header.get("x5c")) |v| if (!isStrings(v)) return error.Malformed;
        const critical: []const json.Value = if (header.get("crit")) |v| if (isStrings(v)) v.array.items else return error.Malformed else &.{};
        var names_b64 = false;
        for (critical) |name| {
            if (!header.contains(name.string) or !isOneOf(name, &known)) return error.Malformed;
            if (eql(u8, name.string, "b64")) names_b64 = true;
        }
        if (header.get("b64")) |v| {
            if (v != .bool) return error.Malformed;
            if (!v.bool and !names_b64) return error.Malformed;
        }
    }
};

/// One JSON object and nothing after it. Of a name given twice the last
/// counts, as in python.
pub fn parseObject(arena: Allocator, text: []const u8) Jws.Error!json.ObjectMap {
    const value = json.parseFromSliceLeaky(json.Value, arena, text, .{ .duplicate_field_behavior = .use_last }) catch |err| switch (err) {
        error.OutOfMemory => |e| return e,
        else => return error.Malformed,
    };
    return if (value == .object) value.object else error.Malformed;
}

/// Base64url without padding, which has one spelling for any bytes.
fn decode(arena: Allocator, text: []const u8) Jws.Error![]const u8 {
    const size = std.base64.url_safe_no_pad.Decoder.calcSizeForSlice(text) catch return error.Malformed;
    return decodeInto(try arena.alloc(u8, size), text);
}

fn decodeInto(buffer: []u8, text: []const u8) error{Malformed}![]const u8 {
    const decoder = std.base64.url_safe_no_pad.Decoder;
    const size = decoder.calcSizeForSlice(text) catch return error.Malformed;
    if (size > buffer.len) return error.Malformed;
    decoder.decode(buffer[0..size], text) catch return error.Malformed;
    return buffer[0..size];
}

test {
    _ = curves;
    _ = @import("jose_tests.zig");
}
