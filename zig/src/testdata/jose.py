# /// script
# requires-python = ">=3.12"
# dependencies = ["cryptography>=45"]
# ///
"""Keys and signatures by python's `cryptography`, for src/jose_tests.zig.

    uv run --script src/testdata/jose.py > src/testdata/jose.json

Keys are new on every run.
"""

import datetime
import json

from cryptography import x509
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec, ed448, ed25519, padding, rsa
from cryptography.hazmat.primitives.asymmetric.utils import decode_dss_signature

Format = serialization.PublicFormat
HASHES = {"256": hashes.SHA256, "384": hashes.SHA384, "512": hashes.SHA512}
CURVES = {"256": ec.SECP256R1, "384": ec.SECP384R1, "512": ec.SECP521R1}


def pem(key, format=Format.SubjectPublicKeyInfo):
    return key.public_key().public_bytes(serialization.Encoding.PEM, format).decode()


def certificate(key, digest=hashes.SHA256()):
    name = x509.Name([x509.NameAttribute(x509.NameOID.COMMON_NAME, "test")])
    start = datetime.datetime(2020, 1, 1)
    builder = x509.CertificateBuilder(name, name, key.public_key(), 1234567, start, start + datetime.timedelta(days=36500))
    return builder.sign(key, digest).public_bytes(serialization.Encoding.PEM).decode()


def sign(alg, key, data):
    family, bits = alg[:2], alg[2:]
    if family == "RS":
        return key.sign(data, padding.PKCS1v15(), HASHES[bits]())
    if family == "PS":
        pss = padding.PSS(mgf=padding.MGF1(HASHES[bits]()), salt_length=padding.PSS.DIGEST_LENGTH)
        return key.sign(data, pss, HASHES[bits]())
    if family == "ES":
        r, s = decode_dss_signature(key.sign(data, ec.ECDSA(HASHES[bits]())))
        size = (key.curve.key_size + 7) // 8
        return r.to_bytes(size, "big") + s.to_bytes(size, "big")
    return key.sign(data)


cases = []


def add(alg, key, text, rounds):
    for i in range(rounds):
        message = bytes((i * 7 + j) % 256 for j in range(i * 37))
        cases.append({"alg": alg, "key": text, "message": message.hex(), "signature": sign(alg, key, message).hex()})


# 2049 and 1025 bits have the encoded message one byte shorter than the key.
for size in (1024, 1025, 1031, 2048, 2049, 3072, 4096):
    key = rsa.generate_private_key(public_exponent=3 if size == 1031 else 65537, key_size=size)
    text = {1025: pem(key, Format.PKCS1), 2048: certificate(key)}.get(size, pem(key))
    for alg in ("RS256", "RS384", "RS512", "PS256", "PS384") + (("PS512",) if size > 1100 else ()):
        add(alg, key, text, 2)
for bits, curve in CURVES.items():
    for i in range(6):
        key = ec.generate_private_key(curve())
        text = [pem(key), certificate(key)][i % 2]
        if i > 3:
            point = key.public_key().public_bytes(serialization.Encoding.X962, Format.CompressedPoint)
            whole = key.public_key().public_bytes(serialization.Encoding.DER, Format.SubjectPublicKeyInfo)
            text = {"spki": whole[: len(whole) - 2 * len(point) + 1].hex(), "compressed": point.hex()}
        add("ES" + bits, key, text, 2)
for name, module in (("Ed25519", ed25519.Ed25519PrivateKey), ("Ed448", ed448.Ed448PrivateKey)):
    for i in range(8):
        key = module.generate()
        add(name, key, pem(key) if i % 2 or name == "Ed448" else certificate(key, None), 2)

print(json.dumps(cases, indent=0))
