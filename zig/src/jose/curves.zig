//! Signature checks on the two curves of JOSE that std lacks: P-521 and
//! Ed448. They only verify. Everything they compute with is public, so
//! nothing here takes care to run in constant time: never use it to sign.

const std = @import("std");
const ff = std.crypto.ff;
const Sha512 = std.crypto.hash.sha2.Sha512;

pub const Error = error{InvalidSignature};

/// Numbers below an odd modulus, kept in Montgomery form.
fn Field(comptime modulus: comptime_int, comptime bits: comptime_int) type {
    return struct {
        const M = ff.Modulus(bits);
        const size = @divCeil(bits, 8);
        const m: M = blk: {
            @setEvalBranchQuota(1_000_000);
            break :blk M.fromBytes(&bytesOf(modulus), .big) catch unreachable;
        };

        fn bytesOf(comptime n: comptime_int) [size]u8 {
            var out: [size]u8 = undefined;
            std.mem.writeInt(@Int(.unsigned, size * 8), &out, n, .big);
            return out;
        }

        fn mont(fe: M.Fe) M.Fe {
            var out = fe;
            m.toMontgomery(&out) catch unreachable;
            return out;
        }

        /// Null when the number is not below the modulus.
        fn from(bytes: []const u8, comptime endian: std.lang.Endian) ?M.Fe {
            return mont(M.Fe.fromBytes(m, bytes, endian) catch return null);
        }

        fn int(comptime n: comptime_int) M.Fe {
            return from(&comptime bytesOf(@mod(n, modulus)), .big).?;
        }

        fn to(fe: M.Fe, comptime endian: std.lang.Endian) [size]u8 {
            var plain = fe;
            m.fromMontgomery(&plain) catch unreachable;
            var out: [size]u8 = undefined;
            plain.toBytes(&out, endian) catch unreachable;
            return out;
        }

        fn pow(fe: M.Fe, comptime exponent: comptime_int) M.Fe {
            return m.powWithEncodedPublicExponent(fe, &comptime bytesOf(exponent), .big) catch unreachable;
        }

        fn invert(fe: M.Fe) M.Fe {
            return pow(fe, modulus - 2);
        }
    };
}

fn bit(scalar: []const u8, i: usize) bool {
    return scalar[scalar.len - 1 - i / 8] >> @intCast(i % 8) & 1 == 1;
}

/// ECDSA with SHA-512 on P-521 (`ES512`).
pub const P521 = struct {
    const F = Field(p, 521);
    const N = Field(n, 521);
    const Fe = F.M.Fe;
    const m = F.m;

    const p = (1 << 521) - 1;
    const n = (1 << 521) - (1 << 264) + 0xfa51868783bf2f966b7fcc0148f709a5d03bb5c9b8899c47aebb6fb71e91386409;
    const b = 0x0051953eb9618e1c9a1f929a21a0b68540eea2da725b99b315f3b8b489918ef109e156193951ec7e937b1652c0bd3bb1bf073573df883d2c34f1ef451fd46b503f00;
    const gx = 0x00c6858e06b70404e9cd9e3ecb662395b4429c648139053fb521f828af606b4d3dbaa14b5e77efe75928fe1dc127a2ffa8de3348b3c1856a429bf97e7e31c2e5bd66;
    const gy = 0x011839296a789a3bc0045c8a5fb42c7d1bd998f54449579b446817afbd17273e662c97ee72995ef42640c550b9013fad0761353c7086a272c24088be94769fd16650;

    pub const coordinate_length = 66;

    /// A point on the curve, other than the one at infinity.
    pub const PublicKey = struct {
        x: Fe,
        y: Fe,

        pub fn fromAffine(x: [coordinate_length]u8, y: [coordinate_length]u8) error{InvalidKey}!PublicKey {
            const key: PublicKey = .{
                .x = F.from(&x, .big) orelse return error.InvalidKey,
                .y = F.from(&y, .big) orelse return error.InvalidKey,
            };
            return if (m.sq(key.y).eql(right(key.x))) key else error.InvalidKey;
        }

        /// The point as SEC 1 writes it, compressed or not.
        pub fn fromSec1(bytes: []const u8) error{InvalidKey}!PublicKey {
            if (bytes.len == 1 + 2 * coordinate_length and bytes[0] == 4)
                return fromAffine(bytes[1..][0..coordinate_length].*, bytes[1 + coordinate_length ..][0..coordinate_length].*);
            if (bytes.len != 1 + coordinate_length or bytes[0] & 0xfe != 2) return error.InvalidKey;
            const x = F.from(bytes[1..], .big) orelse return error.InvalidKey;
            var y = F.pow(right(x), (p + 1) / 4);
            if (!m.sq(y).eql(right(x))) return error.InvalidKey;
            if (F.to(y, .big)[coordinate_length - 1] & 1 != bytes[0] & 1) y = m.sub(F.int(0), y);
            return .{ .x = x, .y = y };
        }

        /// x³ - 3x + b
        fn right(x: Fe) Fe {
            return m.add(m.mul(m.sub(m.sq(x), F.int(3)), x), F.int(b));
        }
    };

    /// `signature` is r and s, as JWS has them.
    pub fn verify(signature: [2 * coordinate_length]u8, message: []const u8, key: PublicKey) Error!void {
        const r = N.from(signature[0..coordinate_length], .big) orelse return error.InvalidSignature;
        const s = N.from(signature[coordinate_length..], .big) orelse return error.InvalidSignature;
        if (r.isZero() or s.isZero()) return error.InvalidSignature;
        var digest: [Sha512.digest_length]u8 = undefined;
        Sha512.hash(message, &digest, .{});
        const e = N.from(&digest, .big).?;
        const w = N.invert(s);
        const u = N.to(N.m.mul(e, w), .big);
        const v = N.to(N.m.mul(r, w), .big);

        const g: Point = .{ .x = F.int(gx), .y = F.int(gy), .z = F.int(1) };
        const q: Point = .{ .x = key.x, .y = key.y, .z = F.int(1) };
        const both = g.add(q);
        var sum: Point = .infinity();
        var i: usize = 521;
        while (i > 0) {
            i -= 1;
            sum = sum.double();
            if (bit(&u, i) and bit(&v, i)) {
                sum = sum.add(both);
            } else if (bit(&u, i)) {
                sum = sum.add(g);
            } else if (bit(&v, i)) sum = sum.add(q);
        }
        if (sum.z.isZero()) return error.InvalidSignature;
        const x = F.to(m.mul(sum.x, m.sq(F.invert(sum.z))), .big);
        // x is below p, which is less than twice n.
        const reduced = N.mont(N.m.reduce(ff.Uint(521).fromBytes(&x, .big) catch unreachable));
        if (!reduced.eql(r)) return error.InvalidSignature;
    }

    /// In Jacobian coordinates; the point at infinity has z = 0.
    const Point = struct {
        x: Fe,
        y: Fe,
        z: Fe,

        fn infinity() Point {
            return .{ .x = F.int(1), .y = F.int(1), .z = F.int(0) };
        }

        fn double(a: Point) Point {
            const delta = m.sq(a.z);
            const gamma = m.sq(a.y);
            const beta = m.mul(a.x, gamma);
            const t = m.mul(m.sub(a.x, delta), m.add(a.x, delta));
            const alpha = m.add(t, m.add(t, t));
            const beta2 = m.add(beta, beta);
            const beta4 = m.add(beta2, beta2);
            const x = m.sub(m.sq(alpha), m.add(beta4, beta4));
            const z = m.sub(m.sub(m.sq(m.add(a.y, a.z)), gamma), delta);
            const g2 = m.sq(m.add(gamma, gamma));
            const y = m.sub(m.mul(alpha, m.sub(beta4, x)), m.add(g2, g2));
            return .{ .x = x, .y = y, .z = z };
        }

        fn add(a: Point, c: Point) Point {
            if (a.z.isZero()) return c;
            if (c.z.isZero()) return a;
            const za = m.sq(a.z);
            const zc = m.sq(c.z);
            const ua = m.mul(a.x, zc);
            const uc = m.mul(c.x, za);
            const sa = m.mul(m.mul(a.y, c.z), zc);
            const sc = m.mul(m.mul(c.y, a.z), za);
            const h = m.sub(uc, ua);
            const r = m.sub(sc, sa);
            if (h.isZero()) return if (r.isZero()) a.double() else infinity();
            const hh = m.sq(h);
            const hhh = m.mul(h, hh);
            const v = m.mul(ua, hh);
            const x = m.sub(m.sub(m.sq(r), hhh), m.add(v, v));
            return .{
                .x = x,
                .y = m.sub(m.mul(r, m.sub(v, x)), m.mul(sa, hhh)),
                .z = m.mul(m.mul(a.z, c.z), h),
            };
        }
    };
};

/// Ed448 without a context (RFC 8032).
pub const Ed448 = struct {
    const F = Field(p, 448);
    const L = Field(l, 446);
    const Fe = F.M.Fe;
    const m = F.m;

    const p = (1 << 448) - (1 << 224) - 1;
    const l = (1 << 446) - 13818066809895115352007386748515426880336692474882178609894547503885;
    const d = -39081;
    const gx = 224580040295924300187604334099896036246789641632564134246125461686950415467406032909029192869357953282578032075146446173674602635247710;
    const gy = 298819210078481492676017930443930673437544040154080242095928241372331506189835876003536878655418784733982303233503462500531545062832660;

    pub const key_length = 57;
    pub const signature_length = 114;

    /// A point on the curve.
    pub const PublicKey = struct {
        point: Point,
        bytes: [key_length]u8,

        pub fn fromBytes(bytes: [key_length]u8) error{InvalidKey}!PublicKey {
            const odd = switch (bytes[key_length - 1]) {
                0 => false,
                0x80 => true,
                else => return error.InvalidKey,
            };
            const y = F.from(bytes[0 .. key_length - 1], .little) orelse return error.InvalidKey;
            const yy = m.sq(y);
            const u = m.sub(yy, F.int(1));
            const v = m.sub(m.mul(F.int(d), yy), F.int(1));
            var x = F.pow(m.mul(u, F.invert(v)), (p + 1) / 4);
            if (!m.mul(v, m.sq(x)).eql(u)) return error.InvalidKey;
            if (x.isZero() and odd) return error.InvalidKey;
            if (isOdd(x) != odd) x = m.sub(F.int(0), x);
            return .{ .point = .{ .x = x, .y = y, .z = F.int(1) }, .bytes = bytes };
        }
    };

    pub fn verify(signature: [signature_length]u8, message: []const u8, key: PublicKey) Error!void {
        const r = signature[0..key_length];
        if (signature[signature_length - 1] != 0) return error.InvalidSignature;
        const s = L.from(signature[key_length .. signature_length - 1], .little) orelse return error.InvalidSignature;

        var hash: std.crypto.hash.sha3.Shake256 = .init(.{});
        hash.update("SigEd448" ++ [_]u8{ 0, 0 });
        hash.update(r);
        hash.update(&key.bytes);
        hash.update(message);
        var digest: [signature_length]u8 = undefined;
        hash.squeeze(&digest);
        const wide = ff.Uint(8 * signature_length).fromBytes(&digest, .little) catch unreachable;

        const scalar = L.to(s, .big);
        const k = L.to(L.mont(L.m.reduce(wide)), .big);
        const g: Point = .{ .x = F.int(gx), .y = F.int(gy), .z = F.int(1) };
        const minus: Point = .{ .x = m.sub(F.int(0), key.point.x), .y = key.point.y, .z = F.int(1) };
        const both = g.add(minus);
        var sum: Point = .{ .x = F.int(0), .y = F.int(1), .z = F.int(1) };
        var i: usize = 446;
        while (i > 0) {
            i -= 1;
            sum = sum.add(sum);
            if (bit(&scalar, i) and bit(&k, i)) {
                sum = sum.add(both);
            } else if (bit(&scalar, i)) {
                sum = sum.add(g);
            } else if (bit(&k, i)) sum = sum.add(minus);
        }
        if (!std.mem.eql(u8, &sum.toBytes(), r)) return error.InvalidSignature;
    }

    fn isOdd(x: Fe) bool {
        return F.to(x, .little)[0] & 1 == 1;
    }

    /// In projective coordinates.
    const Point = struct {
        x: Fe,
        y: Fe,
        z: Fe,

        /// Right for any two points, also equal ones.
        fn add(a: Point, c: Point) Point {
            const zz = m.mul(a.z, c.z);
            const b = m.sq(zz);
            const xx = m.mul(a.x, c.x);
            const yy = m.mul(a.y, c.y);
            const e = m.mul(F.int(d), m.mul(xx, yy));
            const f = m.sub(b, e);
            const g = m.add(b, e);
            const h = m.mul(m.add(a.x, a.y), m.add(c.x, c.y));
            return .{
                .x = m.mul(m.mul(zz, f), m.sub(m.sub(h, xx), yy)),
                .y = m.mul(m.mul(zz, g), m.sub(yy, xx)),
                .z = m.mul(f, g),
            };
        }

        fn toBytes(a: Point) [key_length]u8 {
            const inverse = F.invert(a.z);
            const y = F.to(m.mul(a.y, inverse), .little);
            return y ++ [_]u8{if (isOdd(m.mul(a.x, inverse))) 0x80 else 0};
        }
    };
};
