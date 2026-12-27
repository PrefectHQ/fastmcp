# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Golden auth vectors from Python FastMCP, which the fastmcp-sdk-auth tests replay.

    jwt_vectors.py generate <dir>
        Writes <dir>/jwt_vectors.json: keys, key sets, and tokens, each with
        the verifier configuration and what Python's JWTVerifier returns
        for it (the AccessToken fields, or null for a rejected token). Also
        writes <dir>/bearer_vectors.json: HTTP requests to a Python FastMCP
        app with auth, and the status, headers, and body it answers with,
        and <dir>/introspection_vectors.json: the requests Python's
        IntrospectionTokenVerifier sends and what it makes of each answer.
        Keys are new on every run, so the output differs from run to run.

    jwt_vectors.py check <dir>
        Replays the committed files against Python again and exits non-zero
        when any answer differs, so a FastMCP upgrade that changes a verdict
        is caught without regenerating the keys.

Regenerate with:

    uv run --script interop/jwt_vectors.py generate crates/fastmcp-sdk-auth/tests/golden

Every token's times are fixed far in the past or the future, so the
verdicts do not change as the clock moves.  The Go port generates its
vectors with the same script, so both ports judge the same cases.
"""

import asyncio
import base64
import hashlib
import hmac
import json
import sys
from pathlib import Path

from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec, ed448, ed25519, padding, rsa
from cryptography.hazmat.primitives.asymmetric.utils import decode_dss_signature

import httpx2
from fastmcp import FastMCP
from fastmcp.server.auth import MultiAuth, RemoteAuthProvider
from fastmcp.server.auth.providers.introspection import IntrospectionTokenVerifier
from fastmcp.server.auth.providers.jwt import JWTVerifier, StaticTokenVerifier

PAST = 946684800  # 2000-01-01
FUTURE = 4102444800  # 2100-01-01
ISSUER = "https://idp.example.com"
AUDIENCE = "https://api.example.com/mcp"
JWKS_URI = "https://idp.example.com/.well-known/jwks.json"
SECRET = "a-shared-secret-of-at-least-32-bytes!!"


def b64(data: bytes) -> str:
    return base64.urlsafe_b64encode(data).rstrip(b"=").decode()


def compact(value) -> bytes:
    return json.dumps(value, separators=(",", ":")).encode()


def public_pem(key) -> str:
    return (
        key.public_key()
        .public_bytes(
            serialization.Encoding.PEM,
            serialization.PublicFormat.SubjectPublicKeyInfo,
        )
        .decode()
    )


def int_b64(n: int, size: int | None = None) -> str:
    size = size or (n.bit_length() + 7) // 8
    return b64(n.to_bytes(size, "big"))


def jwk(key, kid) -> dict:
    pub = key.public_key()
    if isinstance(pub, rsa.RSAPublicKey):
        nums = pub.public_numbers()
        out = {"kty": "RSA", "n": int_b64(nums.n), "e": int_b64(nums.e)}
    elif isinstance(pub, ec.EllipticCurvePublicKey):
        nums = pub.public_numbers()
        size = (pub.curve.key_size + 7) // 8
        crv = {"secp256r1": "P-256", "secp384r1": "P-384", "secp521r1": "P-521"}[
            pub.curve.name
        ]
        out = {
            "kty": "EC",
            "crv": crv,
            "x": int_b64(nums.x, size),
            "y": int_b64(nums.y, size),
        }
    elif isinstance(pub, ed25519.Ed25519PublicKey):
        raw = pub.public_bytes(serialization.Encoding.Raw, serialization.PublicFormat.Raw)
        out = {"kty": "OKP", "crv": "Ed25519", "x": b64(raw)}
    else:
        raw = pub.public_bytes(serialization.Encoding.Raw, serialization.PublicFormat.Raw)
        out = {"kty": "OKP", "crv": "Ed448", "x": b64(raw)}
    if kid is not None:
        out["kid"] = kid
    return out


HASHES = {"256": hashes.SHA256, "384": hashes.SHA384, "512": hashes.SHA512}


def sign(alg: str, key, data: bytes, pss_salt: str = "digest") -> bytes:
    if alg == "none":
        return b""
    family, bits = alg[:2], alg[2:]
    if family == "HS":
        digest = {"256": hashlib.sha256, "384": hashlib.sha384, "512": hashlib.sha512}[bits]
        return hmac.new(key, data, digest).digest()
    if family == "RS":
        return key.sign(data, padding.PKCS1v15(), HASHES[bits]())
    if family == "PS":
        salt = (
            padding.PSS.DIGEST_LENGTH if pss_salt == "digest" else padding.PSS.MAX_LENGTH
        )
        return key.sign(
            data, padding.PSS(mgf=padding.MGF1(HASHES[bits]()), salt_length=salt), HASHES[bits]()
        )
    if family == "ES":
        der = key.sign(data, ec.ECDSA(HASHES[bits]()))
        r, s = decode_dss_signature(der)
        size = (key.curve.key_size + 7) // 8
        return r.to_bytes(size, "big") + s.to_bytes(size, "big")
    return key.sign(data)  # EdDSA, Ed25519, Ed448


def token(header: dict, claims: dict, alg: str, key, pss_salt: str = "digest") -> str:
    signing_input = b64(compact(header)) + "." + b64(compact(claims))
    return signing_input + "." + b64(sign(alg, key, signing_input.encode(), pss_salt))


def stray_bits(segment: str) -> str:
    """Respell a segment with bits set past the end of its data, which
    decodes to the same bytes in a lenient decoder."""
    assert len(segment) % 4 in (2, 3), "the segment ends on a whole byte"
    return segment[:-1] + chr(ord(segment[-1]) + 1)


def signed(head: str, payload: str, key) -> str:
    signing_input = head + "." + payload
    return signing_input + "." + b64(sign("RS256", key, signing_input.encode()))


def claims(**extra) -> dict:
    base = {
        "iss": ISSUER,
        "aud": AUDIENCE,
        "sub": "user-1",
        "client_id": "client-1",
        "scope": "read write",
        "iat": PAST,
        "exp": FUTURE,
    }
    for name, value in extra.items():
        if value is DROP:
            base.pop(name, None)
        else:
            base[name] = value
    return base


DROP = object()


def build() -> dict:
    keys = {
        "rsa": rsa.generate_private_key(public_exponent=65537, key_size=2048),
        "rsa2": rsa.generate_private_key(public_exponent=65537, key_size=2048),
        "p256": ec.generate_private_key(ec.SECP256R1()),
        "p384": ec.generate_private_key(ec.SECP384R1()),
        "p521": ec.generate_private_key(ec.SECP521R1()),
        "ed25519": ed25519.Ed25519PrivateKey.generate(),
        "ed448": ed448.Ed448PrivateKey.generate(),
    }
    secret = SECRET.encode()
    public = {name: public_pem(key) for name, key in keys.items()}
    public["secret"] = SECRET
    jwks = {
        "rsa-one": {"keys": [jwk(keys["rsa"], "rsa-1")]},
        "rsa-no-kid": {"keys": [jwk(keys["rsa"], None)]},
        "rsa-two": {"keys": [jwk(keys["rsa"], "rsa-1"), jwk(keys["rsa2"], "rsa-2")]},
        "mixed": {
            "keys": [
                jwk(keys["p256"], "ec-1"),
                {"kty": "RSA", "kid": "broken", "n": "!!", "e": "AQAB"},
                "not an object",
                jwk(keys["rsa"], "rsa-1"),
            ]
        },
        "ec-one": {"keys": [jwk(keys["p256"], "ec-1")]},
        "empty": {"keys": []},
        "okp-one": {"keys": [jwk(keys["ed25519"], "ed-1")]},
        "number kids": {"keys": [jwk(keys["rsa2"], 2), jwk(keys["rsa"], 1)]},
        "list kid": {"keys": [jwk(keys["rsa"], "rsa-1"), {**jwk(keys["rsa2"], None), "kid": ["k"]}]},
        "zero kid": {"keys": [jwk(keys["rsa"], 0)]},
        "for encryption": {"keys": [{**jwk(keys["rsa"], "rsa-1"), "use": "enc", "alg": "RSA-OAEP"}]},
        "flawed": {
            "keys": [
                {k: v for k, v in jwk(keys["rsa2"], "no-e").items() if k != "e"},
                {**jwk(keys["p256"], "bad-curve"), "crv": "P-192"},
                {**jwk(keys["p256"], "short-x"), "x": b64(b"\x01" * 31)},
                {**jwk(keys["p256"], "off-curve"), "y": jwk(keys["p384"], None)["y"][:43]},
                {**jwk(keys["ed448"], "ed448")},
                jwk(keys["rsa"], "rsa-1"),
            ]
        },
        "checked": {
            "keys": [
                {**jwk(keys["rsa"], "bad-use"), "use": "foo"},
                {**jwk(keys["rsa"], "ops-mismatch"), "use": "enc", "key_ops": ["verify"]},
                {**jwk(keys["rsa"], "ops-string"), "use": "sig", "key_ops": "verify"},
                {**jwk(keys["rsa"], "ops-alone"), "key_ops": "verify"},
                {**jwk(keys["rsa"], "ops-list"), "use": "sig", "key_ops": ["verify", "sign"]},
                {**jwk(keys["rsa"], "alg-number"), "alg": 256},
                {**jwk(keys["rsa"], "x5u-not-url"), "x5u": "ftp://example.com/cert"},
                {**jwk(keys["rsa"], "oth"), "oth": []},
                {**jwk(keys["rsa"], "padded-n"), "n": jwk(keys["rsa"], None)["n"] + "="},
                {**jwk(keys["rsa"], "e-number"), "e": 65537},
                {**jwk(keys["rsa"], "number-kid"), "kid": 7},
                {**jwk(keys["rsa"], "empty-list-kid"), "kid": []},
            ]
        },
        "ec-padded": {"keys": [{**jwk(keys["p256"], "ec-1"), "x": b64(b"\x00" + base64.urlsafe_b64decode(jwk(keys["p256"], None)["x"] + "="))}]},
        "more flaws": {
            "keys": [
                {**jwk(keys["rsa"], "bad-e"), "e": "!!"},
                {**jwk(keys["rsa"], "huge-e"), "e": int_b64(2**40 + 1)},
                {**jwk(keys["p256"], "bad-y"), "y": "!!"},
                {**jwk(keys["p256"], "bad-x"), "x": "!!"},
                {**jwk(keys["p256"], "long-x"), "x": b64(b"\x01" * 33)},
                jwk(keys["rsa"], "rsa-1"),
            ]
        },
        "okp flaws": {
            "keys": [
                jwk(keys["ed448"], "ed448"),
                {"kty": "OKP", "crv": "X25519", "kid": "x25519", "x": jwk(keys["ed25519"], None)["x"]},
                {**jwk(keys["ed25519"], "bad-x"), "x": "!!"},
                {**jwk(keys["ed25519"], "short-x"), "x": b64(b"\x01" * 31)},
                jwk(keys["ed25519"], "ed-1"),
            ]
        },
        "object kid": {"keys": [jwk(keys["rsa"], "rsa-1"), {**jwk(keys["rsa2"], None), "kid": {"a": 1}}]},
        "keys missing": {},
        "keys null": {"keys": None},
        "keys a string": {"keys": "abc"},
        "keys an object": {"keys": {"rsa-1": jwk(keys["rsa"], "rsa-1")}},
        "keys a number": {"keys": 7},
        "not an object": [jwk(keys["rsa"], "rsa-1")],
    }
    # Bodies that are not JSON at all, served as they are.
    jwks_raw = {"not json": "{\"keys\": ["}

    def static(key: str, alg: str, **cfg) -> dict:
        return {"algorithm": alg, "public_key": key, **cfg}

    def remote(name: str, alg: str = "RS256", **cfg) -> dict:
        return {"algorithm": alg, "jwks": name, **cfg}

    rs = keys["rsa"]
    hdr = {"alg": "RS256", "typ": "JWT"}
    std = {"issuer": ISSUER, "audience": AUDIENCE}
    cases: list[dict] = []

    def case(name: str, verifier: dict, tok: str) -> None:
        cases.append({"name": name, "verifier": verifier, "token": tok})

    # Expiry and not-before.
    case("valid", static("rsa", "RS256", **std), token(hdr, claims(), "RS256", rs))
    case("expired", static("rsa", "RS256", **std), token(hdr, claims(exp=PAST), "RS256", rs))
    case("no exp", static("rsa", "RS256", **std), token(hdr, claims(exp=DROP), "RS256", rs))
    case("float exp", static("rsa", "RS256", **std), token(hdr, claims(exp=FUTURE + 0.75), "RS256", rs))
    case("string exp", static("rsa", "RS256", **std), token(hdr, claims(exp="4102444800"), "RS256", rs))
    case("nbf ahead", static("rsa", "RS256", **std), token(hdr, claims(nbf=FUTURE), "RS256", rs))
    case("nbf past", static("rsa", "RS256", **std), token(hdr, claims(nbf=PAST), "RS256", rs))

    # Audience shapes.
    case("aud list has it", static("rsa", "RS256", **std), token(hdr, claims(aud=["other", AUDIENCE]), "RS256", rs))
    case("aud list lacks it", static("rsa", "RS256", **std), token(hdr, claims(aud=["other"]), "RS256", rs))
    case("aud wrong", static("rsa", "RS256", **std), token(hdr, claims(aud="https://evil.example"), "RS256", rs))
    case("aud missing", static("rsa", "RS256", **std), token(hdr, claims(aud=DROP), "RS256", rs))
    case("aud number", static("rsa", "RS256", **std), token(hdr, claims(aud=7), "RS256", rs))
    case(
        "audience list, aud string",
        static("rsa", "RS256", issuer=ISSUER, audience=["x", AUDIENCE]),
        token(hdr, claims(), "RS256", rs),
    )
    case(
        "audience list, aud list",
        static("rsa", "RS256", issuer=ISSUER, audience=["x", AUDIENCE]),
        token(hdr, claims(aud=["y", AUDIENCE]), "RS256", rs),
    )
    case(
        "audience list, no overlap",
        static("rsa", "RS256", issuer=ISSUER, audience=["x", "y"]),
        token(hdr, claims(aud=["z"]), "RS256", rs),
    )
    case("no audience configured", static("rsa", "RS256", issuer=ISSUER), token(hdr, claims(aud="anything"), "RS256", rs))

    # Issuer.
    case("iss wrong", static("rsa", "RS256", **std), token(hdr, claims(iss="https://evil.example"), "RS256", rs))
    case("iss missing", static("rsa", "RS256", **std), token(hdr, claims(iss=DROP), "RS256", rs))
    case(
        "issuer list",
        static("rsa", "RS256", issuer=["https://other.example", ISSUER], audience=AUDIENCE),
        token(hdr, claims(), "RS256", rs),
    )
    case(
        "issuer list lacks it",
        static("rsa", "RS256", issuer=["https://other.example"], audience=AUDIENCE),
        token(hdr, claims(), "RS256", rs),
    )
    case("no issuer configured", static("rsa", "RS256"), token(hdr, claims(iss="https://anyone.example"), "RS256", rs))

    # Scopes and identity.
    case("scp list", static("rsa", "RS256", **std), token(hdr, claims(scope=DROP, scp=["a", "b"]), "RS256", rs))
    case("scp string", static("rsa", "RS256", **std), token(hdr, claims(scope=DROP, scp="a b"), "RS256", rs))
    case("scope wins over scp", static("rsa", "RS256", **std), token(hdr, claims(scope="a", scp=["b"]), "RS256", rs))
    case("scope number falls to scp", static("rsa", "RS256", **std), token(hdr, claims(scope=5, scp=["b"]), "RS256", rs))
    case("scope list of numbers", static("rsa", "RS256", **std), token(hdr, claims(scope=[1, 2]), "RS256", rs))
    case("no scopes", static("rsa", "RS256", **std), token(hdr, claims(scope=DROP), "RS256", rs))
    case(
        "required scopes present",
        static("rsa", "RS256", required_scopes=["read"], **std),
        token(hdr, claims(), "RS256", rs),
    )
    case(
        "required scopes missing",
        static("rsa", "RS256", required_scopes=["admin"], **std),
        token(hdr, claims(), "RS256", rs),
    )
    case("client id from azp", static("rsa", "RS256", **std), token(hdr, claims(client_id=DROP, azp="azp-1"), "RS256", rs))
    case("client id from sub", static("rsa", "RS256", **std), token(hdr, claims(client_id=DROP), "RS256", rs))
    case("client id unknown", static("rsa", "RS256", **std), token(hdr, claims(client_id=DROP, sub=DROP), "RS256", rs))
    case("client id empty", static("rsa", "RS256", **std), token(hdr, claims(client_id=""), "RS256", rs))
    case("client id number", static("rsa", "RS256", **std), token(hdr, claims(client_id=42), "RS256", rs))
    case("sub number", static("rsa", "RS256", **std), token(hdr, claims(sub=42), "RS256", rs))
    case("nested claims", static("rsa", "RS256", **std), token(hdr, claims(act={"sub": "agent"}, roles=["a"]), "RS256", rs))

    # Algorithms and keys.
    case("alg none", static("rsa", "RS256", **std), token({"alg": "none"}, claims(), "none", None))
    case(
        "hs256 signed with the rsa public key",
        static("rsa", "RS256", **std),
        token({"alg": "HS256"}, claims(), "HS256", public["rsa"].encode()),
    )
    case("rs256 to an hs256 verifier", static("secret", "HS256", **std), token(hdr, claims(), "RS256", rs))
    case("alg differs from configured", static("rsa", "RS256", **std), token({"alg": "RS384"}, claims(), "RS384", rs))
    case("signed by another key", static("rsa", "RS256", **std), token(hdr, claims(), "RS256", keys["rsa2"]))
    case("two segments", static("rsa", "RS256", **std), ".".join(token(hdr, claims(), "RS256", rs).split(".")[:2]))
    case("not base64", static("rsa", "RS256", **std), "e30.e30.%%%")
    case("tampered payload", static("rsa", "RS256", **std), tamper(token(hdr, claims(), "RS256", rs)))
    case("crit unknown", static("rsa", "RS256", **std), token({"alg": "RS256", "crit": ["exp"], "exp": 1}, claims(), "RS256", rs))
    case("crit not a list", static("rsa", "RS256", **std), token({"alg": "RS256", "crit": "kid", "kid": "k"}, claims(), "RS256", rs))
    case("crit names a missing header", static("rsa", "RS256", **std), token({"alg": "RS256", "crit": ["kid"]}, claims(), "RS256", rs))
    case("crit names a known header", static("rsa", "RS256", **std), token({"alg": "RS256", "crit": ["kid"], "kid": "k"}, claims(), "RS256", rs))
    for alg in ["HS256", "HS384", "HS512"]:
        case(alg, static("secret", alg, **std), token({"alg": alg}, claims(), alg, secret))
    for alg in ["RS256", "RS384", "RS512", "PS256", "PS384", "PS512"]:
        case(alg, static("rsa", alg, **std), token({"alg": alg}, claims(), alg, rs))
    case("PS256 with the longest salt", static("rsa", "PS256", **std), token({"alg": "PS256"}, claims(), "PS256", rs, "max"))
    for alg, key in [("ES256", "p256"), ("ES384", "p384"), ("ES512", "p521")]:
        case(alg, static(key, alg, **std), token({"alg": alg}, claims(), alg, keys[key]))
    case("ES256 with a P-384 key", static("p384", "ES256", **std), token({"alg": "ES256"}, claims(), "ES384", keys["p384"]))
    case("EdDSA", static("ed25519", "EdDSA", **std), token({"alg": "EdDSA"}, claims(), "EdDSA", keys["ed25519"]))
    case("Ed25519", static("ed25519", "Ed25519", **std), token({"alg": "Ed25519"}, claims(), "Ed25519", keys["ed25519"]))
    case("EdDSA header to an Ed25519 verifier", static("ed25519", "Ed25519", **std), token({"alg": "EdDSA"}, claims(), "EdDSA", keys["ed25519"]))
    case("Ed448", static("ed448", "Ed448", **std), token({"alg": "Ed448"}, claims(), "Ed448", keys["ed448"]))

    # Key sets.
    kid = lambda k: {"alg": "RS256", "kid": k}
    case("jwks kid", remote("rsa-one", **std), token(kid("rsa-1"), claims(), "RS256", rs))
    case("jwks unknown kid", remote("rsa-one", **std), token(kid("rsa-9"), claims(), "RS256", rs))
    case("jwks second kid", remote("rsa-two", **std), token(kid("rsa-2"), claims(), "RS256", keys["rsa2"]))
    case("jwks kid of the other key", remote("rsa-two", **std), token(kid("rsa-1"), claims(), "RS256", keys["rsa2"]))
    case("jwks no kid, one key", remote("rsa-one", **std), token(hdr, claims(), "RS256", rs))
    case("jwks no kid, two keys", remote("rsa-two", **std), token(hdr, claims(), "RS256", rs))
    case("jwks empty kid", remote("rsa-one", **std), token(kid(""), claims(), "RS256", rs))
    case("jwks number kid", remote("rsa-one", **std), token({"alg": "RS256", "kid": 1}, claims(), "RS256", rs))
    case("jwks key without kid", remote("rsa-no-kid", **std), token(kid("rsa-1"), claims(), "RS256", rs))
    case("jwks key without kid, token without kid", remote("rsa-no-kid", **std), token(hdr, claims(), "RS256", rs))
    case("jwks skips unusable keys", remote("mixed", **std), token(kid("rsa-1"), claims(), "RS256", rs))
    case("jwks kid of an incompatible key", remote("mixed", **std), token(kid("ec-1"), claims(), "RS256", rs))
    case("jwks kid of a broken key", remote("mixed", **std), token(kid("broken"), claims(), "RS256", rs))
    case("jwks ec", remote("ec-one", "ES256", **std), token({"alg": "ES256", "kid": "ec-1"}, claims(), "ES256", keys["p256"]))
    case("jwks empty", remote("empty", **std), token(kid("rsa-1"), claims(), "RS256", rs))
    case("jwks okp", remote("okp-one", "EdDSA", **std), token({"alg": "EdDSA", "kid": "ed-1"}, claims(), "EdDSA", keys["ed25519"]))
    case("jwks number kid matches", remote("number kids", **std), token({"alg": "RS256", "kid": 1}, claims(), "RS256", rs))
    case("jwks float kid matches", remote("number kids", **std), token({"alg": "RS256", "kid": 1.0}, claims(), "RS256", rs))
    case("jwks true kid matches 1", remote("number kids", **std), token({"alg": "RS256", "kid": True}, claims(), "RS256", rs))
    case("jwks string kid does not match a number", remote("number kids", **std), token(kid("1"), claims(), "RS256", rs))
    case("jwks list kid in the token", remote("rsa-one", **std), token({"alg": "RS256", "kid": ["rsa-1"]}, claims(), "RS256", rs))
    case("jwks empty list kid in the token", remote("rsa-one", **std), token({"alg": "RS256", "kid": []}, claims(), "RS256", rs))
    case("jwks list kid in a key", remote("list kid", **std), token(kid("rsa-1"), claims(), "RS256", rs))
    case("jwks zero kid is no kid", remote("zero kid", **std), token(hdr, claims(), "RS256", rs))
    case("jwks _default names the key without kid", remote("rsa-no-kid", **std), token(kid("_default"), claims(), "RS256", rs))
    case("jwks key for encryption", remote("for encryption", **std), token(kid("rsa-1"), claims(), "RS256", rs))
    for name in ["no-e", "bad-curve", "short-x", "off-curve", "ed448", "rsa-1"]:
        case(f"jwks flawed set, kid {name}", remote("flawed", **std), token(kid(name), claims(), "RS256", rs))
    for name in ["short-x", "off-curve"]:
        case(f"jwks flawed set, ES256 kid {name}", remote("flawed", "ES256", **std), token({"alg": "ES256", "kid": name}, claims(), "ES256", keys["p256"]))
    for name in ["bad-use", "ops-mismatch", "ops-string", "ops-alone", "ops-list", "alg-number", "x5u-not-url", "oth", "padded-n", "e-number"]:
        case(f"jwks checked key {name}", remote("checked", **std), token(kid(name), claims(), "RS256", rs))
    case("jwks checked set, no kid", remote("checked", **std), token(hdr, claims(), "RS256", rs))
    case("jwks ec coordinate with a leading zero", remote("ec-padded", "ES256", **std), token({"alg": "ES256", "kid": "ec-1"}, claims(), "ES256", keys["p256"]))
    for name in ["bad-e", "huge-e", "bad-x", "bad-y", "long-x", "rsa-1"]:
        alg, key = ("ES256", keys["p256"]) if name in ("bad-x", "bad-y", "long-x") else ("RS256", rs)
        case(f"jwks more flaws, kid {name}", remote("more flaws", alg, **std), token({"alg": alg, "kid": name}, claims(), alg, key))
    for name in ["ed448", "x25519", "bad-x", "short-x", "ed-1"]:
        case(f"jwks okp flaws, kid {name}", remote("okp flaws", "EdDSA", **std), token({"alg": "EdDSA", "kid": name}, claims(), "EdDSA", keys["ed25519"]))
    case("jwks object kid in a key", remote("object kid", **std), token(kid("rsa-1"), claims(), "RS256", rs))
    for name in ["keys missing", "keys null", "keys a string", "keys an object", "keys a number", "not an object", "not json"]:
        case(f"jwks {name}", remote(name, **std), token(kid("rsa-1"), claims(), "RS256", rs))

    # Claim values of unusual types, as Python compares them.
    for name, value in [
        ("float", 1.5),
        ("whole float", 3.0),
        ("large float", 1e20),
        ("tiny float", 1.5e-7),
        ("true", True),
        ("list", ["a"]),
        ("object", {"a": 1}),
        ("empty object", {}),
    ]:
        case(f"client id {name}", static("rsa", "RS256", **std), token(hdr, claims(client_id=value), "RS256", rs))
    case("client id false falls to azp", static("rsa", "RS256", **std), token(hdr, claims(client_id=False, azp="azp-1"), "RS256", rs))
    case("client id zero falls to sub", static("rsa", "RS256", **std), token(hdr, claims(client_id=0), "RS256", rs))
    case("sub empty", static("rsa", "RS256", **std), token(hdr, claims(client_id=DROP, sub=""), "RS256", rs))
    case("exp true", static("rsa", "RS256", **std), token(hdr, claims(exp=True), "RS256", rs))
    case("exp false", static("rsa", "RS256", **std), token(hdr, claims(exp=False), "RS256", rs))
    case("exp null", static("rsa", "RS256", **std), token(hdr, claims(exp=None), "RS256", rs))
    case("exp list", static("rsa", "RS256", **std), token(hdr, claims(exp=[FUTURE]), "RS256", rs))
    case("nbf true", static("rsa", "RS256", **std), token(hdr, claims(nbf=True), "RS256", rs))
    case("nbf string", static("rsa", "RS256", **std), token(hdr, claims(nbf="0"), "RS256", rs))
    case("iss number", static("rsa", "RS256", **std), token(hdr, claims(iss=1), "RS256", rs))
    case("scope split on any whitespace", static("rsa", "RS256", **std), token(hdr, claims(scope="a\tb\u2003c\x1fd\u0085e  "), "RS256", rs))
    case("scope list with null", static("rsa", "RS256", **std), token(hdr, claims(scope=["a", None]), "RS256", rs))
    case("required scope from scp", static("rsa", "RS256", required_scopes=["b"], **std), token(hdr, claims(scope=DROP, scp=["b"]), "RS256", rs))
    case("crit empty", static("rsa", "RS256", **std), token({"alg": "RS256", "crit": []}, claims(), "RS256", rs))
    case("crit null", static("rsa", "RS256", **std), token({"alg": "RS256", "crit": None}, claims(), "RS256", rs))
    case("crit names a number", static("rsa", "RS256", **std), token({"alg": "RS256", "crit": [1]}, claims(), "RS256", rs))

    # Header parameters, which joserfc checks.
    for name, extra in [
        ("typ number", {"typ": 1}),
        ("kid number", {"kid": 1}),
        ("kid null", {"kid": None}),
        ("cty list", {"cty": ["a"]}),
        ("jku not a URL", {"jku": "ftp://example.com/jwks"}),
        ("jku a URL", {"jku": "https://example.com/jwks"}),
        ("jwk not an object", {"jwk": "k"}),
        ("x5c numbers", {"x5c": [1]}),
        ("b64 true", {"b64": True}),
        ("b64 false without crit", {"b64": False}),
        ("b64 a string", {"b64": "no", "crit": ["b64"]}),
        ("unknown parameter", {"zzz": 1}),
    ]:
        case(f"header {name}", static("rsa", "RS256", **std), token({"alg": "RS256", **extra}, claims(), "RS256", rs))
    unencoded = {"alg": "RS256", "b64": False, "crit": ["b64"]}
    plain = claims(iss=DROP, aud=DROP)
    signing_input = b64(compact(unencoded)) + "." + compact(plain).decode()
    case("header b64 false with crit", static("rsa", "RS256"), signing_input + "." + b64(sign("RS256", rs, signing_input.encode())))
    case("header too long", static("rsa", "RS256", **std), token({"alg": "RS256", "pad": "x" * 400}, claims(), "RS256", rs))
    case("header just short enough", static("rsa", "RS256", **std), token({"alg": "RS256", "pad": "x" * 360}, claims(), "RS256", rs))

    # Malformed tokens.
    good = token(hdr, claims(), "RS256", rs)
    head, payload, sig = good.split(".")
    case("header not an object", static("rsa", "RS256", **std), token(["RS256"], claims(), "RS256", rs))
    case("claims not an object", static("rsa", "RS256", **std), token(hdr, ["a"], "RS256", rs))
    case("four segments", static("rsa", "RS256", **std), good + ".x")
    case("empty signature", static("rsa", "RS256", **std), head + "." + payload + ".")
    case("padded signature", static("rsa", "RS256", **std), good + "=" * (-len(sig) % 4 or 4))
    case("no alg", static("rsa", "RS256", **std), token({"typ": "JWT"}, claims(), "RS256", rs))
    case("header with trailing data", static("rsa", "RS256", **std), signed(b64(compact(hdr) + b" x"), b64(compact(claims())), rs))
    case("claims with trailing data", static("rsa", "RS256", **std), signed(b64(compact(hdr)), b64(compact(claims()) + b" x"), rs))
    case("signature with stray bits", static("rsa", "RS256", **std), head + "." + payload + "." + stray_bits(sig))
    case("alg in lower case", static("rsa", "RS256", **std), token({"alg": "rs256"}, claims(), "RS256", rs))

    # MultiAuth: the source IDs of configured verifiers, and the client ID
    # it qualifies a verified token's with.
    multi = [
        {"name": "jwt with an issuer", "sources": [{"jwt": {"public_key": "rsa", "issuer": ISSUER}}]},
        {"name": "jwt with issuers and a jwks", "sources": [{"jwt": {"jwks": JWKS_URI, "issuer": ["https://b.example", "https://a.example"]}}]},
        {"name": "jwt with a non-ascii issuer", "sources": [{"jwt": {"public_key": "rsa", "issuer": "https://idp.example.com/t\u00e9nant"}}]},
        {"name": "introspection", "sources": [{"introspection": "https://idp.example.com/introspect"}]},
        {"name": "remote", "sources": [{"remote": {"public_key": "rsa", "issuer": ISSUER}}]},
        {
            "name": "two sources",
            "sources": [{"jwt": {"public_key": "rsa2", "issuer": "https://other.example"}}, {"jwt": {"public_key": "rsa", "issuer": ISSUER}}],
            "token": token(hdr, claims(sub="us\u00e9r-1"), "RS256", rs),
        },
        {
            "name": "named source",
            "sources": [{"id": "partner", "jwt": {"public_key": "rsa", "issuer": ISSUER}}],
            "token": token(hdr, claims(), "RS256", rs),
        },
        {
            "name": "no subject",
            "sources": [{"id": "partner", "jwt": {"public_key": "rsa"}}],
            "token": token(hdr, claims(sub=DROP, iss=DROP), "RS256", rs),
        },
        {
            "name": "nested",
            "sources": [{"id": "outer", "multi": [{"id": "inner", "jwt": {"public_key": "rsa"}}]}],
            "token": token(hdr, claims(), "RS256", rs),
        },
    ]

    return {
        "generated_with": "fastmcp 4.2.8",
        "keys": public,
        "jwks": jwks,
        "jwks_raw": jwks_raw,
        "cases": cases,
        "multi": multi,
    }


def tamper(tok: str) -> str:
    head, payload, sig = tok.split(".")
    data = json.loads(base64.urlsafe_b64decode(payload + "=="))
    data["sub"] = "someone-else"
    return head + "." + b64(compact(data)) + "." + sig


def verifier_for(cfg: dict, vectors: dict) -> JWTVerifier:
    kwargs = {
        "algorithm": cfg["algorithm"],
        "issuer": cfg.get("issuer"),
        "audience": cfg.get("audience"),
        "required_scopes": cfg.get("required_scopes"),
    }
    if "jwks" in cfg:
        if cfg["jwks"] in vectors["jwks_raw"]:
            raw = vectors["jwks_raw"][cfg["jwks"]]
            transport = httpx2.MockTransport(lambda request: httpx2.Response(200, text=raw))
        else:
            body = vectors["jwks"][cfg["jwks"]]
            transport = httpx2.MockTransport(lambda request: httpx2.Response(200, json=body))
        return JWTVerifier(
            jwks_uri=JWKS_URI, http_client=httpx2.AsyncClient(transport=transport), **kwargs
        )
    return JWTVerifier(public_key=vectors["keys"][cfg["public_key"]], **kwargs)


async def verdict(cfg: dict, tok: str, vectors: dict):
    result = await verifier_for(cfg, vectors).verify_token(tok)
    if result is None:
        return None
    dumped = result.model_dump(mode="json")
    return {
        "client_id": dumped["client_id"],
        "scopes": dumped["scopes"],
        "expires_at": dumped["expires_at"],
        "subject": dumped["subject"],
        "resource": dumped["resource"],
        "claims": dumped["claims"],
    }


def multi_source(spec: dict, vectors: dict):
    if "jwt" in spec:
        cfg = spec["jwt"]
        if "jwks" in cfg:
            return JWTVerifier(jwks_uri=cfg["jwks"], issuer=cfg.get("issuer"))
        return JWTVerifier(public_key=vectors["keys"][cfg["public_key"]], issuer=cfg.get("issuer"))
    if "introspection" in spec:
        return IntrospectionTokenVerifier(introspection_url=spec["introspection"], client_id="c", client_secret="s")
    if "remote" in spec:
        return RemoteAuthProvider(
            token_verifier=multi_source({"jwt": spec["remote"]}, vectors),
            authorization_servers=["https://auth.example.com"],
            base_url="https://api.example.com",
        )
    return multi_auth(spec["multi"], vectors)


def multi_auth(sources: list[dict], vectors: dict) -> MultiAuth:
    built = [multi_source(spec, vectors) for spec in sources]
    if all("id" in spec for spec in sources):
        return MultiAuth(verifiers={spec["id"]: v for spec, v in zip(sources, built, strict=True)})
    return MultiAuth(verifiers=built)


async def multi_verdict(c: dict, vectors: dict) -> dict:
    auth = multi_auth(c["sources"], vectors)
    out = {"source_ids": auth._source_ids}
    if "token" in c:
        result = await auth.verify_token(c["token"])
        out["client_id"] = result.client_id
        out["original_client_id"] = result.original_client_id
    return out


async def verdicts(vectors: dict) -> None:
    for c in vectors["cases"]:
        c["expect"] = await verdict(c["verifier"], c["token"], vectors)
    for c in vectors["multi"]:
        c["expect"] = await multi_verdict(c, vectors)


# The introspection vectors: what Python's IntrospectionTokenVerifier sends
# to an RFC 7662 endpoint, and what it makes of each answer.

INTROSPECTION_URL = "https://idp.example.com/introspect"
LATER = FUTURE


def active(**extra) -> dict:
    base = {"active": True, "client_id": "client-1", "sub": "user-1", "scope": "read write", "exp": LATER}
    for name, value in extra.items():
        if value is DROP:
            base.pop(name, None)
        else:
            base[name] = value
    return base


def introspection_cases() -> list[dict]:
    cases = []

    def case(name, body, status=200, raw=None, **cfg):
        cases.append({"name": name, "verifier": cfg, "status": status, "body": body, "raw": raw})

    case("active", active())
    case("inactive", {"active": False})
    case("no active", active(active=DROP))
    case("active as a string", active(active="false"))
    case("active zero", active(active=0))
    case("status 201", active(), status=201)
    case("status 401", {"error": "invalid_client"}, status=401)
    case("not json", None, raw="<html>")
    case("not an object", None, raw="[1]")
    case("expired", active(exp=PAST))
    case("exp true", active(exp=True))
    case("exp false", active(exp=False))
    case("exp zero", active(exp=0))
    case("exp float", active(exp=LATER + 0.5))
    case("exp string", active(exp=str(LATER)))
    case("exp empty string", active(exp=""))
    case("exp null", active(exp=None))
    case("no exp", active(exp=DROP))
    case("client id from sub", active(client_id=DROP))
    case("client id empty falls to sub", active(client_id=""))
    case("client id unknown", active(client_id=DROP, sub=DROP))
    case("client id from null sub", active(client_id=DROP, sub=None))
    case("client id number", active(client_id=7))
    case("sub number", active(sub=7))
    case("sub empty", active(sub=""))
    case("scope list", active(scope=["a", "b"]))
    case("scope list with numbers and blanks", active(scope=["a", 1, "", 0, None, 2.5, True]))
    case("scope number", active(scope=5))
    case("scope null", active(scope=None))
    case("scope with odd whitespace", active(scope=" a\tb\u2003c\x1fd "))
    case("required scopes present", active(), required_scopes=["read"])
    case("required scopes missing", active(), required_scopes=["admin"])
    case("audience matches", active(aud="https://api.example.com/mcp"), audience="https://api.example.com/mcp")
    case("audience in a list", active(aud=["x", "https://api.example.com/mcp"]), audience=["y", "https://api.example.com/mcp"])
    case("audience missing", active(), audience="https://api.example.com/mcp")
    case("audience wrong", active(aud="https://evil.example"), audience="https://api.example.com/mcp")
    case("audience empty list", active(aud=[]), audience="https://api.example.com/mcp")
    case("audience list with a number", active(aud=["https://api.example.com/mcp", 1]), audience="https://api.example.com/mcp")
    case("audience list with an empty string", active(aud=["https://api.example.com/mcp", ""]), audience="https://api.example.com/mcp")
    case("audience not checked", active(aud=7))
    case("post credentials", active(), client_auth_method="client_secret_post")
    case("client id list", active(client_id=["a"]))
    case("client id empty list falls to sub", active(client_id=[]))
    case("scope list with a list", active(scope=["a", ["b"]]))
    case("exp list", active(exp=[LATER]))
    case("exp empty list", active(exp=[]))
    return cases


async def introspection_verdict(c: dict) -> dict:
    sent = []

    def answer(request: httpx2.Request) -> httpx2.Response:
        sent.append(request)
        if c["raw"] is not None:
            return httpx2.Response(c["status"], text=c["raw"])
        return httpx2.Response(c["status"], json=c["body"])

    cfg = c["verifier"]
    verifier = IntrospectionTokenVerifier(
        introspection_url=INTROSPECTION_URL,
        client_id="resource-server",
        client_secret="s3cret:with/odd chars",
        client_auth_method=cfg.get("client_auth_method", "client_secret_basic"),
        required_scopes=cfg.get("required_scopes"),
        audience=cfg.get("audience"),
        http_client=httpx2.AsyncClient(transport=httpx2.MockTransport(answer)),
    )
    result = await verifier.verify_token("opaque-token")
    request = sent[0]
    return {
        "request": {
            "method": request.method,
            "url": str(request.url),
            "authorization": request.headers.get("authorization"),
            "content_type": request.headers.get("content-type"),
            "accept": request.headers.get("accept"),
            "form": request.content.decode(),
        },
        "expect": None if result is None else {
            "client_id": result.client_id,
            "scopes": result.scopes,
            "expires_at": result.expires_at,
            "subject": result.subject,
            "claims": result.claims,
        },
    }


# The bearer vectors: requests to Python FastMCP's HTTP app, answered
# without running the MCP endpoint, which a rejected request never reaches.

TOKENS = {
    "good": {"client_id": "client-1", "scopes": ["read", "write"], "sub": "user-1"},
    "narrow": {"client_id": "client-1", "scopes": [], "sub": "user-1"},
    "stale": {"client_id": "client-1", "scopes": ["read"], "expires_at": PAST},
}

PROVIDERS = {
    "verifier": lambda: StaticTokenVerifier(tokens=TOKENS, required_scopes=["read"]),
    "verifier without scopes": lambda: StaticTokenVerifier(tokens=TOKENS),
    "remote": lambda: RemoteAuthProvider(
        token_verifier=StaticTokenVerifier(tokens=TOKENS, required_scopes=["read"]),
        authorization_servers=["https://auth.example.com"],
        base_url="https://api.example.com",
        resource_name="Notes API",
        resource_documentation="https://docs.example.com/notes",
    ),
    "remote with scope check": lambda: RemoteAuthProvider(
        token_verifier=StaticTokenVerifier(tokens=TOKENS),
        authorization_servers=["https://auth.example.com/tenant/"],
        base_url="https://API.example.com:443/v1/",
        required_scopes=["read", "write"],
        challenge_scopes=["api://notes/read", "api://notes/write"],
        scopes_supported=["read", "write", "admin"],
    ),
    "remote at the root": lambda: RemoteAuthProvider(
        token_verifier=StaticTokenVerifier(tokens=TOKENS),
        authorization_servers=["https://auth.example.com"],
        base_url="http://localhost:8000",
    ),
}

PRM = "/.well-known/oauth-protected-resource"

# No "Bearer " request: HTTP strips the whitespace that ends a field value,
# so a server receives "Bearer", which the "bearer without a token" request
# covers.
REQUESTS = {
    "no authorization": ("POST", "/mcp", {}),
    "basic": ("POST", "/mcp", {"authorization": "Basic dXNlcjpwYXNz"}),
    "bearer without a token": ("POST", "/mcp", {"authorization": "Bearer"}),
    "unknown token": ("POST", "/mcp", {"authorization": "Bearer nope"}),
    "expired token": ("POST", "/mcp", {"authorization": "Bearer stale"}),
    "lower-case scheme": ("POST", "/mcp", {"authorization": "bearer narrow"}),
    "narrow token": ("POST", "/mcp", {"authorization": "Bearer narrow"}),
    "query token": ("POST", "/mcp?access_token=good", {}),
    "metadata": ("GET", PRM + "/mcp", {}),
    "metadata v1": ("GET", PRM + "/v1/mcp", {}),
    "metadata at the root": ("GET", PRM + "/mcp", {}),
    "metadata cors": ("GET", PRM + "/mcp", {"origin": "https://app.example.com"}),
    "metadata preflight": (
        "OPTIONS",
        PRM + "/mcp",
        {
            "origin": "https://app.example.com",
            "access-control-request-method": "GET",
            "access-control-request-headers": "mcp-protocol-version",
        },
    ),
    "metadata preflight for post": (
        "OPTIONS",
        PRM + "/mcp",
        {"origin": "https://app.example.com", "access-control-request-method": "POST"},
    ),
    "metadata preflight for a header": (
        "OPTIONS",
        PRM + "/mcp",
        {
            "origin": "https://app.example.com",
            "access-control-request-method": "GET",
            "access-control-request-headers": "authorization",
        },
    ),
    "metadata options": ("OPTIONS", PRM + "/mcp", {}),
    "metadata head": ("HEAD", PRM + "/mcp", {}),
    "metadata preflight without origin": ("OPTIONS", PRM + "/mcp", {"access-control-request-method": "GET"}),
    "metadata preflight, private network": (
        "OPTIONS",
        PRM + "/mcp",
        {
            "origin": "https://app.example.com",
            "access-control-request-method": "GET",
            "access-control-request-private-network": "true",
        },
    ),
    "metadata preflight, every failure": (
        "OPTIONS",
        PRM + "/mcp",
        {
            "origin": "https://app.example.com",
            "access-control-request-method": "get",
            "access-control-request-headers": "mcp-protocol-version, x-other",
            "access-control-request-private-network": "false",
        },
    ),
    "metadata preflight, spaced headers": (
        "OPTIONS",
        PRM + "/mcp",
        {
            "origin": "https://app.example.com",
            "access-control-request-method": "OPTIONS",
            "access-control-request-headers": " Content-Type ,MCP-Protocol-Version",
        },
    ),
    "metadata preflight, empty headers": (
        "OPTIONS",
        PRM + "/mcp",
        {"origin": "null", "access-control-request-method": "GET", "access-control-request-headers": ""},
    ),
    "bearer with two spaces": ("POST", "/mcp", {"authorization": "Bearer  good"}),
    "bearer in capitals": ("POST", "/mcp", {"authorization": "BEARER narrow"}),
    "metadata post": ("POST", PRM + "/mcp", {}),
}

# Which requests each provider answers in the vectors.
PLAN = {
    "verifier": [
        "no authorization",
        "basic",
        "bearer without a token",
        "unknown token",
        "expired token",
        "narrow token",
        "query token",
    ],
    "verifier without scopes": ["no authorization", "unknown token"],
    "remote": [
        "no authorization",
        "unknown token",
        "narrow token",
        "metadata",
        "metadata cors",
        "metadata preflight",
        "metadata preflight for post",
        "metadata preflight for a header",
        "metadata options",
        "metadata post",
        "metadata head",
        "metadata preflight without origin",
        "metadata preflight, private network",
        "metadata preflight, every failure",
        "metadata preflight, spaced headers",
        "metadata preflight, empty headers",
        "bearer with two spaces",
        "bearer in capitals",
    ],
    "remote with scope check": [
        "no authorization",
        "unknown token",
        "lower-case scheme",
        "metadata v1",
    ],
    "remote at the root": ["no authorization", "metadata at the root"],
}

KEPT_HEADERS = (
    "allow",
    "cache-control",
    "content-type",
    "www-authenticate",
    "vary",
    "access-control-allow-origin",
    "access-control-allow-methods",
    "access-control-allow-headers",
    "access-control-max-age",
)


async def asgi(app, method: str, target: str, headers: dict) -> dict:
    path, _, query = target.partition("?")
    scope = {
        "type": "http",
        "asgi": {"version": "3.0"},
        "http_version": "1.1",
        "method": method,
        "scheme": "http",
        "path": path,
        "raw_path": path.encode(),
        "query_string": query.encode(),
        "root_path": "",
        "headers": [(b"host", b"127.0.0.1:8000")]
        + [(k.encode(), v.encode()) for k, v in headers.items()],
        "client": ("127.0.0.1", 50000),
        "server": ("127.0.0.1", 8000),
        "state": {},
    }
    sent = False
    messages = []

    async def receive():
        nonlocal sent
        if not sent:
            sent = True
            return {"type": "http.request", "body": b"{}", "more_body": False}
        await asyncio.Event().wait()

    async def send(message):
        messages.append(message)

    await app(scope, receive, send)
    start = next(m for m in messages if m["type"] == "http.response.start")
    body = b"".join(m.get("body", b"") for m in messages if m["type"] == "http.response.body")
    kept = {}
    for name, value in start["headers"]:
        name = name.decode().lower()
        if name in KEPT_HEADERS:
            kept[name] = value.decode()
    # Starlette writes Allow from a set, whose order changes with each
    # process's string hashing, so the vectors hold it sorted.
    if "allow" in kept:
        kept["allow"] = ", ".join(sorted(kept["allow"].split(", ")))
    return {"status": start["status"], "headers": kept, "body": body.decode()}


async def bearer_vectors() -> dict:
    cases = []
    for provider, requests in PLAN.items():
        server = FastMCP("golden", auth=PROVIDERS[provider]())
        app = server.http_app(path="/mcp", stateless_http=True)
        for name in requests:
            method, target, headers = REQUESTS[name]
            response = await asgi(app, method, target, headers)
            cases.append(
                {
                    "provider": provider,
                    "request": name,
                    "method": method,
                    "target": target,
                    "headers": headers,
                    "response": response,
                }
            )
    return {"generated_with": "fastmcp 4.2.8", "cases": cases}


def write(path: Path, value: dict) -> None:
    path.write_text(json.dumps(value, indent=2, sort_keys=False) + "\n")


async def main() -> int:
    command, directory = sys.argv[1], Path(sys.argv[2])
    jwt_path = directory / "jwt_vectors.json"
    bearer_path = directory / "bearer_vectors.json"
    introspection_path = directory / "introspection_vectors.json"
    if command == "generate":
        vectors = build()
        await verdicts(vectors)
        write(jwt_path, vectors)
        write(bearer_path, await bearer_vectors())
        introspection = introspection_cases()
        for c in introspection:
            c.update(await introspection_verdict(c))
        write(introspection_path, {"generated_with": "fastmcp 4.2.8", "cases": introspection})
        return 0
    committed = json.loads(jwt_path.read_text())
    failures = []
    for c in committed["cases"]:
        got = await verdict(c["verifier"], c["token"], committed)
        if got != c["expect"]:
            failures.append(f"jwt {c['name']}: Python now returns {got!r}")
    for c in committed["multi"]:
        got = await multi_verdict(c, committed)
        if got != c["expect"]:
            failures.append(f"multi {c['name']}: Python now returns {got!r}")
    bearer = await bearer_vectors()
    for want, got in zip(json.loads(bearer_path.read_text())["cases"], bearer["cases"], strict=True):
        if want != got:
            failures.append(f"bearer {want['provider']} {want['request']}: Python now returns {got['response']!r}")
    for c in json.loads(introspection_path.read_text())["cases"]:
        got = await introspection_verdict(c)
        if got["expect"] != c["expect"] or got["request"] != c["request"]:
            failures.append(f"introspection {c['name']}: Python now returns {got!r}")
    for failure in failures:
        print(failure, file=sys.stderr)
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(asyncio.run(main()))
