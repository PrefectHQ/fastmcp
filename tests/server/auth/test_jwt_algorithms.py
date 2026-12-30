import json
from base64 import urlsafe_b64encode

import pytest
from joserfc import jwk, jwt

from fastmcp.server.auth.providers.jwt import JWTVerifier, RSAKeyPair
from tests.utilities.httpx2_mock import HTTPXMock


@pytest.mark.parametrize("kid", [None, "shared"])
async def test_jwks_allowlist_uses_token_key_type(
    kid: str | None, rsa_key_pair: RSAKeyPair, httpx_mock: HTTPXMock
):
    jwks_uri = "https://issuer.example/keys"
    rsa_key = jwk.import_key(rsa_key_pair.public_key, "RSA").as_dict()
    ec_private_key = jwk.generate_key("EC", "P-256")
    ec_key = ec_private_key.as_dict(private=False)
    ec_header = {"alg": "ES256"}
    if kid is not None:
        rsa_key["kid"] = ec_key["kid"] = ec_header["kid"] = kid
    httpx_mock.add_response(url=jwks_uri, json={"keys": [rsa_key, ec_key]})
    verifier = JWTVerifier(jwks_uri=jwks_uri, algorithms=["RS256", "ES256"])

    rsa_token = rsa_key_pair.create_token(subject="rsa-user", kid=kid)
    ec_token = jwt.encode(ec_header, {"sub": "ec-user"}, ec_private_key)

    rsa_access = await verifier.verify_token(rsa_token)
    ec_access = await verifier.verify_token(ec_token)
    assert rsa_access is not None
    assert rsa_access.subject == "rsa-user"
    assert ec_access is not None
    assert ec_access.subject == "ec-user"
    assert len(httpx_mock.get_requests()) == 1


async def test_jwks_disallowed_algorithm_is_rejected_before_fetch(
    rsa_key_pair: RSAKeyPair, httpx_mock: HTTPXMock
):
    verifier = JWTVerifier(
        jwks_uri="https://issuer.example/keys", algorithms=["ES256", "PS256"]
    )

    assert await verifier.verify_token(rsa_key_pair.create_token(kid="rsa")) is None
    assert not httpx_mock.get_requests()


@pytest.mark.parametrize("header", [{}, {"alg": "none"}, {"alg": ["RS256"]}])
async def test_jwks_invalid_algorithm_header_is_rejected_before_fetch(
    header: dict[str, object], httpx_mock: HTTPXMock
):
    verifier = JWTVerifier(
        jwks_uri="https://issuer.example/keys", algorithms=["RS256", "ES256"]
    )
    encoded_header = urlsafe_b64encode(json.dumps(header).encode()).decode().rstrip("=")

    assert await verifier.verify_token(f"{encoded_header}.e30.") is None
    assert not httpx_mock.get_requests()


@pytest.mark.parametrize("algorithm", [None, "RS256"])
async def test_single_algorithm_and_default(
    algorithm: str | None, rsa_key_pair: RSAKeyPair
):
    verifier = JWTVerifier(public_key=rsa_key_pair.public_key, algorithm=algorithm)
    assert verifier.algorithm == "RS256"
    assert await verifier.verify_token(rsa_key_pair.create_token()) is not None


async def test_static_rsa_allowlist(rsa_key_pair: RSAKeyPair):
    verifier = JWTVerifier(
        public_key=rsa_key_pair.public_key, algorithms=["RS256", "RS384"]
    )
    assert await verifier.verify_token(rsa_key_pair.create_token()) is not None

    key = jwk.import_key(rsa_key_pair.private_key.get_secret_value(), "RSA")
    token = jwt.encode({"alg": "RS384"}, {"sub": "rsa-user"}, key, algorithms=["RS384"])
    assert await verifier.verify_token(token) is not None


async def test_static_hmac_allowlist():
    key = jwk.generate_key("oct", 512)
    secret = key.raw_value
    verifier = JWTVerifier(public_key=secret, algorithms=["HS256", "HS384"])

    for algorithm in ("HS256", "HS384"):
        token = jwt.encode(
            {"alg": algorithm}, {"sub": "hmac-user"}, key, algorithms=[algorithm]
        )
        assert await verifier.verify_token(token) is not None


@pytest.mark.parametrize(
    ("algorithms", "algorithm", "message"),
    [
        ([], None, "at least one"),
        (["RS256"], "RS256", "either algorithm or algorithms"),
        (["RS256", "RS999"], None, "Unsupported algorithm: RS999"),
        (["HS256", "RS256"], None, "cannot be combined"),
    ],
)
def test_invalid_algorithm_allowlist(
    algorithms: list[str], algorithm: str | None, message: str
):
    with pytest.raises(ValueError, match=message):
        JWTVerifier(public_key=b"test-key", algorithms=algorithms, algorithm=algorithm)


def test_jwks_allowlist_rejects_hmac():
    with pytest.raises(ValueError, match="cannot be used with jwks_uri"):
        JWTVerifier(
            jwks_uri="https://issuer.example/keys", algorithms=["HS256", "HS384"]
        )


async def test_single_algorithm_keeps_one_argument_jwks_lookup(
    rsa_key_pair: RSAKeyPair, httpx_mock: HTTPXMock
):
    jwks_uri = "https://issuer.example/keys"
    rsa_key = jwk.import_key(rsa_key_pair.public_key, "RSA").as_dict()
    rsa_key["kid"] = "current"
    httpx_mock.add_response(url=jwks_uri, json={"keys": [rsa_key]})
    lookups: list[str | None] = []

    class OneArgumentVerifier(JWTVerifier):
        async def _get_jwks_key(self, kid: str | None) -> str:
            lookups.append(kid)
            return await super()._get_jwks_key(kid)

    verifier = OneArgumentVerifier(jwks_uri=jwks_uri)
    token = rsa_key_pair.create_token(subject="rsa-user", kid="current")

    access = await verifier.verify_token(token)
    assert access is not None
    assert access.subject == "rsa-user"
    assert lookups == ["current"]


async def test_verification_key_override_receives_the_token(
    rsa_key_pair: RSAKeyPair,
):
    tokens: list[str] = []

    class StaticKeyVerifier(JWTVerifier):
        async def _get_verification_key(self, token: str) -> str | bytes:
            tokens.append(token)
            return rsa_key_pair.public_key

    verifier = StaticKeyVerifier(jwks_uri="https://issuer.example/keys")
    token = rsa_key_pair.create_token(subject="rsa-user")

    access = await verifier.verify_token(token)
    assert access is not None
    assert access.subject == "rsa-user"
    assert tokens == [token]
